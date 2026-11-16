package compaction

import (
	"bytes"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func (a *attempt) summarize(reader io.Reader, budget int64) (string, error) {
	source := summarySource{reader: reader}
	checkpoint := ""
	for part := 1; ; part++ {
		if err := a.callback.Err(); err != nil {
			return "", err
		}

		limit := a.fragmentLimit(checkpoint, budget, part)
		end, err := source.peek(limit)
		if err != nil {
			return "", err
		}
		if len(source.pending) == 0 {
			break
		}
		if a.calls >= a.compactor.config.MaxSummaryCalls {
			return "", errors.New("compaction: summary call limit reached")
		}
		var req model.Request
		for {
			req = a.summaryRequest(checkpoint, string(source.pending[:end]), budget, part)
			size := estimate(req)
			if end > 0 && size.Tokens <= a.compactor.config.SummaryInputWindowTokens {
				prepared, err := sdk.NewPreparedRequest(a.model, req)
				if err != nil {
					return "", err
				}
				native, err := a.compactor.nativeCount(a.callback, prepared)
				if err != nil {
					return "", err
				}
				if !native.Known || native.Tokens <= a.compactor.config.SummaryInputWindowTokens {
					break
				}
			}
			end /= 2
			if newline := bytes.LastIndexByte(source.pending[:end], '\n'); newline > 0 {
				end = newline + 1
			}
			for end > 0 && !utf8.RuneStart(source.pending[end]) {
				end--
			}
			if end != 0 {
				continue
			}
			if checkpoint == "" {
				return "", errors.New("compaction: summary instructions or first transcript rune cannot fit input window")
			}
			shorter, err := a.summarize(strings.NewReader(checkpoint), max(1, budget/2))
			if err != nil {
				return "", err
			}
			if len(shorter) >= len(checkpoint) {
				return "", errors.New("compaction: running checkpoint cannot be compressed further")
			}
			a.logger.DebugContext(a.callback, "compressed running checkpoint", "before_bytes", len(checkpoint), "after_bytes", len(shorter))
			checkpoint = shorter
			end, err = source.peek(a.fragmentLimit(checkpoint, budget, part))
			if err != nil {
				return "", err
			}
		}
		a.logger.DebugContext(a.callback, "summarizing fragment", "part", part, "bytes", end)
		next, err := a.generate(req)
		if err != nil {
			return "", err
		}
		checkpoint = next
		source.consume(end)
	}
	if checkpoint == "" {
		return "", errors.New("compaction: no conversation to summarize")
	}
	return checkpoint, nil
}

// fragmentLimit conservatively applies the local estimator before preparing text.
func (a *attempt) fragmentLimit(checkpoint string, budget int64, part int) int {
	ceiling := int64(math.MaxInt)
	if a.compactor.config.SummaryInputWindowTokens <= ceiling/4 {
		ceiling = a.compactor.config.SummaryInputWindowTokens * 4
	}
	overhead := estimateBytes(a.summaryRequest(checkpoint, "", budget, part))
	return int(max(0, ceiling-overhead))
}

// summarySource owns reusable scratch storage. Requests freeze their text before
// consume shifts the unread suffix, so retained requests never alias this buffer.
type summarySource struct {
	reader  io.Reader
	pending []byte
	eof     bool
}

func (s *summarySource) peek(limit int) (int, error) {
	want := max(limit, utf8.UTFMax)
	if want <= math.MaxInt-utf8.UTFMax {
		want += utf8.UTFMax
	}
	for len(s.pending) < want && !s.eof {
		size := min(want-len(s.pending), 32<<10)
		start := len(s.pending)
		s.pending = slices.Grow(s.pending, size)
		n, err := io.ReadFull(s.reader, s.pending[start:start+size])
		s.pending = s.pending[:start+n]
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			s.eof = true
		} else if err != nil {
			return 0, err
		}
	}
	end := min(limit, len(s.pending))
	if end < len(s.pending) {
		if newline := bytes.LastIndexByte(s.pending[:end], '\n'); newline > 0 {
			end = newline + 1
		}
	}
	for end > 0 && end < len(s.pending) && !utf8.RuneStart(s.pending[end]) {
		end--
	}
	return end, nil
}
func (s *summarySource) consume(n int) {
	remaining := copy(s.pending, s.pending[n:])
	s.pending = s.pending[:remaining]
}
