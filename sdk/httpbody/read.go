// Package httpbody reads bounded HTTP bodies using content length as a size hint.
package httpbody

import (
	"errors"
	"io"
	"math"
)

// Read reads at most limit+1 bytes, allowing callers to detect oversized bodies.
// Length is untrusted; an inaccurate hint never truncates or validates the body.
func Read(r io.Reader, limit, length int64) ([]byte, error) {
	if limit < 0 || limit >= math.MaxInt {
		return nil, errors.New("HTTP body limit is outside the supported range")
	}
	maximum := limit + 1
	bounded := io.LimitReader(r, maximum)
	if length <= 0 || length > 64<<10 {
		return io.ReadAll(bounded)
	}
	data := make([]byte, int(min(length+1, maximum)))
	filled := 0
	for filled < len(data) {
		n, err := bounded.Read(data[filled:])
		filled += n
		if err == io.EOF {
			return data[:filled], nil
		}
		if err != nil {
			return data[:filled], err
		}
	}
	if int64(filled) == maximum {
		return data, nil
	}
	tail, err := io.ReadAll(bounded)
	return append(data, tail...), err
}
