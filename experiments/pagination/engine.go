//go:build darwin || linux

// Package pagination compares experimental continuation strategies without changing SDK tools.
package pagination

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Query fixes a query's scope, matching rules, and page limits.
type Query struct {
	Kind, Path, Pattern, Mode string
	Limit, MaxBytes           int
	MaxFileBytes              int64
}

// Entry is a matching line, matching file/count, glob path, or raw read line.
type Entry struct {
	Path  string `json:"path"`
	Line  int    `json:"line,omitempty"`
	Text  string `json:"text,omitempty"`
	Count int    `json:"count,omitempty"`
}

// Page includes continuation metadata in its serialized byte budget.
type Page struct {
	Entries       []Entry `json:"entries"`
	NextCursor    string  `json:"next_cursor"`
	SkippedBinary int     `json:"skipped_binary"`
	SkippedLarge  int     `json:"skipped_large"`
}

// Stats records logical filesystem calls, including reads served from the OS cache.
type Stats struct {
	Opens, ReadCalls, ReadBytes, DirReads, Stats int64
	ActiveCursors, OpenFiles                     int
}

type source struct {
	Dev      uint64 `json:"d"`
	Inode    uint64 `json:"i"`
	Size     int64  `json:"s"`
	Modified int64  `json:"m"`
}

type position struct {
	Path   string  `json:"p,omitempty"`
	Line   int     `json:"l,omitempty"`
	Byte   int64   `json:"b,omitempty"`
	Offset uint64  `json:"o,omitempty"`
	Source *source `json:"f,omitempty"`
}

type token struct {
	Version  int      `json:"v"`
	Strategy string   `json:"s"`
	Query    string   `json:"q"`
	Position position `json:"p,omitempty"`
	ID       string   `json:"id,omitempty"`
	Sequence uint64   `json:"n,omitempty"`
}

type item struct{ name, relative string }
type frame struct {
	item
	info    os.FileInfo
	entries []os.DirEntry
	index   int
}
type traversal struct {
	root    string
	started bool
	frames  []frame
	after   string
}

type liveState struct {
	query    Query
	walk     *traversal
	pending  *item
	position position
	file     *os.File
	reader   *bufio.Reader
	readByte int64
	sequence uint64
	used     time.Time
	timer    *time.Timer
}

// Engine owns live cursors. Stateless strategies retain no query resources.
type Engine struct {
	mu       sync.Mutex
	strategy string
	closed   bool
	stats    Stats
	live     map[string]*liveState
}

// New creates rescan, position, or live engines. Unknown strategies fail in Next.
func New(strategy string) *Engine { return &Engine{strategy: strategy} }

// Stats returns cumulative counters and currently retained resources.
func (e *Engine) Stats() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.stats
	out.ActiveCursors = len(e.live)
	return out
}

// Close stops expiry timers and releases every live cursor.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	for id := range e.live {
		e.release(id)
	}
	return nil
}

// Expire releases cursors idle for a minute. It also permits deterministic lifecycle tests.
func (e *Engine) Expire(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, state := range e.live {
		if now.Sub(state.used) >= time.Minute {
			e.release(id)
		}
	}
}

func (e *Engine) release(id string) {
	state := e.live[id]
	if state == nil {
		return
	}
	if state.timer != nil {
		state.timer.Stop()
	}
	if state.file != nil {
		e.closeFile(state.file)
	}
	delete(e.live, id)
}

func normalize(q Query) (Query, error) {
	if q.Kind != "search" && q.Kind != "glob" && q.Kind != "read" {
		return q, fmt.Errorf("unknown query kind %q", q.Kind)
	}
	if q.Path == "" {
		q.Path = "."
	}
	if q.Limit == 0 {
		switch q.Kind {
		case "search":
			q.Limit = 200
		case "glob":
			q.Limit = 1000
		case "read":
			q.Limit = 2000
		}
	}
	if q.MaxBytes == 0 {
		q.MaxBytes = 64 << 10
		if q.Kind == "read" {
			q.MaxBytes = 1 << 20
		}
	}
	if q.MaxFileBytes == 0 {
		q.MaxFileBytes = 1 << 20
	}
	if q.Limit < 1 || q.MaxBytes < 1 || q.MaxFileBytes < 1 || q.MaxFileBytes == math.MaxInt64 {
		return q, fmt.Errorf("limits must be positive and bounded")
	}
	if q.Kind == "search" {
		if q.Pattern == "" {
			return q, fmt.Errorf("search pattern must not be empty")
		}
		if q.Mode == "" {
			q.Mode = "content"
		}
		if q.Mode != "content" && q.Mode != "files" && q.Mode != "count" {
			return q, fmt.Errorf("invalid search mode")
		}
	}
	if q.Kind == "glob" && q.Pattern == "" {
		return q, fmt.Errorf("glob pattern must not be empty")
	}
	return q, nil
}

func join(base, name string) string {
	if name == "" {
		return base
	}
	return strings.TrimRight(base, string(os.PathSeparator)) + string(os.PathSeparator) + name
}

func queryKey(q Query) (string, string, error) {
	root := q.Path
	if !filepath.IsAbs(root) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", "", err
		}
		root = join(cwd, root)
	}
	data, err := json.Marshal(struct {
		Query Query
		Root  string
	}{q, root})
	if err != nil {
		return "", "", err
	}
	hash := sha256.Sum256(data)
	return root, base64.RawURLEncoding.EncodeToString(hash[:]), nil
}

func encodeToken(t token) string {
	if t.Strategy == "rescan" {
		t.Position = position{Offset: t.Position.Offset, Source: t.Position.Source}
	} else if t.Strategy == "position" {
		t.Position.Offset = 0
	}
	data, _ := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(data)
}
func decodeToken(raw, strategy, key string) (token, error) {
	var t token
	if len(raw) > 16384 {
		return t, fmt.Errorf("cursor exceeds supported length")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &t) != nil || t.Version != 1 || t.Strategy != strategy || t.Query != key {
		return t, fmt.Errorf("invalid cursor or query changed")
	}
	if t.Position.Line < 0 || t.Position.Byte < 0 {
		return t, fmt.Errorf("invalid cursor position")
	}
	return t, nil
}

// Next produces one bounded page. Live tokens are single-use; cancellation releases their state.
func (e *Engine) Next(ctx context.Context, input Query, cursor string) (Page, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	empty := Page{Entries: []Entry{}}
	if e.closed {
		return empty, os.ErrClosed
	}
	if e.strategy != "rescan" && e.strategy != "position" && e.strategy != "live" {
		return empty, fmt.Errorf("unknown strategy %q", e.strategy)
	}
	q, err := normalize(input)
	if err != nil {
		return empty, err
	}
	root, key, err := queryKey(q)
	if err != nil {
		return empty, err
	}
	t := token{Version: 1, Strategy: e.strategy, Query: key}
	if cursor != "" {
		t, err = decodeToken(cursor, e.strategy, key)
		if err != nil {
			return empty, err
		}
	}
	state := &liveState{query: q, walk: &traversal{root: root}, position: t.Position}
	if e.strategy == "live" {
		if cursor != "" {
			state = e.live[t.ID]
			if state == nil || state.sequence != t.Sequence {
				return empty, fmt.Errorf("cursor is stale or belongs to another engine")
			}
		} else {
			if len(e.live) >= 16 {
				return empty, fmt.Errorf("live cursor limit reached")
			}
			var id [12]byte
			if _, err := rand.Read(id[:]); err != nil {
				return empty, err
			}
			t.ID = hex.EncodeToString(id[:])
		}
	}
	if err := ctx.Err(); err != nil {
		if e.strategy == "live" {
			e.release(t.ID)
		}
		return empty, err
	}
	if e.strategy == "position" {
		state.walk.after = state.position.Path
	}
	b := builder{page: empty, limit: q.Limit, maxBytes: q.MaxBytes, token: t}
	if q.Kind == "read" {
		err = e.readPage(ctx, q, root, state, &b)
	} else {
		err = e.searchPage(ctx, q, state, &b)
	}
	if err != nil {
		if state.file != nil && e.strategy != "live" {
			e.closeFile(state.file)
			state.file = nil
		}
		if e.strategy == "live" {
			e.release(t.ID)
			if cursor == "" && state.file != nil {
				e.closeFile(state.file)
				state.file = nil
			}
		}
		return b.page, err
	}
	if b.next != nil && len(b.page.Entries) == 0 {
		if e.strategy == "live" {
			e.release(t.ID)
			if cursor == "" && state.file != nil {
				e.closeFile(state.file)
				state.file = nil
			}
		} else if state.file != nil {
			e.closeFile(state.file)
		}
		return empty, fmt.Errorf("matching entry exceeds output budget; increase MaxBytes")
	}
	if b.next != nil {
		state.position = *b.next
		if e.strategy == "live" {
			state.sequence++
			state.used = time.Now()
			t.Sequence = state.sequence
			if e.live == nil {
				e.live = make(map[string]*liveState)
			}
			e.live[t.ID] = state
			if state.timer != nil {
				state.timer.Stop()
			}
			state.timer = time.AfterFunc(time.Minute, func() { e.Expire(time.Now()) })
		} else {
			t.Position = *b.next
		}
		b.page.NextCursor = encodeToken(t)
	}
	if e.strategy == "live" && b.next == nil {
		e.release(t.ID)
		if cursor == "" && state.file != nil {
			e.closeFile(state.file)
			state.file = nil
		}
	}
	if state.file != nil && e.strategy != "live" {
		e.closeFile(state.file)
		state.file = nil
	}
	data, marshalErr := json.Marshal(b.page)
	if marshalErr != nil || len(data) > q.MaxBytes {
		if e.strategy == "live" {
			e.release(t.ID)
		}
		return empty, fmt.Errorf("entry and continuation exceed output budget; increase MaxBytes")
	}
	return b.page, nil
}

type builder struct {
	page                   Page
	limit, maxBytes, bytes int
	token                  token
	next                   *position
	metadata               int
	metadataPath           string
}

func (b *builder) add(entry Entry, p position) bool {
	if len(b.page.Entries) >= b.limit {
		b.next = &p
		return false
	}
	encoded, _ := json.Marshal(entry)
	if b.metadata == 0 || b.metadataPath != p.Path {
		t := b.token
		t.Position = p
		if p.Line > 0 {
			t.Position.Line = math.MaxInt
		}
		t.Position.Offset = math.MaxUint64
		if p.Source != nil {
			t.Position.Byte = math.MaxInt64
		}
		if t.Strategy == "live" {
			t.Sequence = math.MaxUint64
			t.Position = position{}
		}
		metadata, _ := json.Marshal(Page{Entries: []Entry{}, NextCursor: encodeToken(t), SkippedBinary: math.MaxInt, SkippedLarge: math.MaxInt})
		b.metadata, b.metadataPath = len(metadata), p.Path
	}
	extra := len(encoded)
	if len(b.page.Entries) > 0 {
		extra++
	}
	if b.metadata+b.bytes+extra > b.maxBytes {
		b.next = &p
		return false
	}
	b.bytes += extra
	b.page.Entries = append(b.page.Entries, entry)
	return true
}

func (e *Engine) stat(name string) (os.FileInfo, error) { e.stats.Stats++; return os.Stat(name) }
func (e *Engine) openFile(name string) (*os.File, error) {
	e.stats.Opens++
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	e.stats.OpenFiles++
	e.stats.Stats++
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil {
		e.closeFile(f)
		return nil, err
	}
	return f, nil
}
func (e *Engine) closeFile(f *os.File) { _ = f.Close(); e.stats.OpenFiles-- }

type countedReader struct {
	e *Engine
	r io.Reader
}

func (r countedReader) Read(p []byte) (int, error) {
	r.e.stats.ReadCalls++
	n, err := r.r.Read(p)
	r.e.stats.ReadBytes += int64(n)
	return n, err
}

func dfsCompare(a, b string) int {
	aa, bb := strings.Split(filepath.ToSlash(a), "/"), strings.Split(filepath.ToSlash(b), "/")
	for i := 0; i < min(len(aa), len(bb)); i++ {
		if c := strings.Compare(aa[i], bb[i]); c != 0 {
			return c
		}
	}
	return len(aa) - len(bb)
}

func (w *traversal) enter(e *Engine, next item, info os.FileInfo) error {
	for _, ancestor := range w.frames {
		if os.SameFile(info, ancestor.info) {
			return nil
		}
	}
	e.stats.DirReads++
	entries, err := os.ReadDir(next.name)
	if err != nil {
		return err
	}
	w.frames = append(w.frames, frame{item: next, info: info, entries: entries})
	return nil
}

func (w *traversal) next(ctx context.Context, e *Engine) (*item, error) {
	if !w.started {
		w.started = true
		info, err := e.stat(w.root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("scope is not a regular file or directory")
			}
			return &item{name: w.root}, nil
		}
		if err := w.enter(e, item{name: w.root}, info); err != nil {
			return nil, err
		}
	}
	for len(w.frames) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f := &w.frames[len(w.frames)-1]
		if f.index == len(f.entries) {
			w.frames[len(w.frames)-1] = frame{}
			w.frames = w.frames[:len(w.frames)-1]
			continue
		}
		entry := f.entries[f.index]
		f.index++
		relative := entry.Name()
		if f.relative != "" {
			relative = join(f.relative, relative)
		}
		if w.after != "" && dfsCompare(relative, w.after) < 0 && !strings.HasPrefix(w.after, relative+string(os.PathSeparator)) {
			continue
		}
		next := item{name: join(f.name, entry.Name()), relative: relative}
		info, err := e.stat(next.name)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			if err := w.enter(e, next, info); err != nil {
				return nil, err
			}
			continue
		}
		if info.Mode().IsRegular() {
			return &next, nil
		}
	}
	return nil, io.EOF
}

func globMatch(pattern, name string) (bool, error) {
	segments, parts := strings.Split(strings.TrimPrefix(pattern, "./"), "/"), strings.Split(filepath.ToSlash(name), "/")
	previous := make([]bool, len(parts)+1)
	previous[0] = true
	for _, segment := range segments {
		if segment == "" || segment == ".." {
			return false, fmt.Errorf("glob requires nonempty relative segments")
		}
		if _, err := path.Match(segment, ""); err != nil {
			return false, err
		}
		next := make([]bool, len(parts)+1)
		if segment == "**" {
			next[0] = previous[0]
			for i := 1; i <= len(parts); i++ {
				next[i] = previous[i] || next[i-1]
			}
		} else {
			for i, part := range parts {
				match, _ := path.Match(segment, part)
				next[i+1] = previous[i] && match
			}
		}
		previous = next
	}
	return previous[len(parts)], nil
}

func (e *Engine) searchPage(ctx context.Context, q Query, state *liveState, b *builder) error {
	var re *regexp.Regexp
	var err error
	if q.Kind == "search" {
		re, err = regexp.Compile(q.Pattern)
	} else {
		_, err = globMatch(q.Pattern, "")
	}
	if err != nil {
		return err
	}
	seen := uint64(0)
	var scan lineScanner
	if q.Kind == "search" {
		scan.reader = bufio.NewReaderSize(nil, 32<<10)
	}
	for {
		current := state.pending
		state.pending = nil
		if current == nil {
			current, err = state.walk.next(ctx, e)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.ToSlash(current.relative)
		if name == "" {
			name = q.Path
		}
		p := position{Path: current.relative}
		if q.Kind == "glob" {
			matched, err := globMatch(q.Pattern, current.relative)
			if err != nil {
				return err
			}
			if !matched {
				continue
			}
			if e.strategy == "rescan" && seen < state.position.Offset {
				seen++
				continue
			}
			p.Offset = seen
			if !b.add(Entry{Path: name}, p) {
				state.pending = current
				return nil
			}
			seen++
			continue
		}
		file, err := e.openFile(current.name)
		if err != nil {
			return err
		}
		stage := *b
		found := 0
		nextSeen := seen
		binary, large, err := scan.scan(ctx, e, file, q.MaxFileBytes, func(line int, data []byte) {
			if stage.next != nil || q.Mode == "files" && found > 0 {
				return
			}
			if q.Mode == "content" && e.strategy != "rescan" && current.relative == state.position.Path && line < state.position.Line {
				return
			}
			if !re.Match(data) {
				return
			}
			found++
			if q.Mode != "content" {
				return
			}
			if e.strategy == "rescan" && nextSeen < state.position.Offset {
				nextSeen++
				return
			}
			p := position{Path: current.relative, Line: line, Offset: nextSeen}
			if stage.add(Entry{Path: name, Line: line, Text: string(data)}, p) {
				nextSeen++
			}
		})
		e.closeFile(file)
		if err != nil {
			return err
		}
		if large {
			b.page.SkippedLarge++
			continue
		}
		if binary {
			b.page.SkippedBinary++
			continue
		}
		seen = nextSeen
		if q.Mode == "content" {
			*b = stage
		} else if found > 0 {
			if e.strategy == "rescan" && seen < state.position.Offset {
				seen++
				continue
			}
			p.Offset = seen
			entry := Entry{Path: name}
			if q.Mode == "count" {
				entry.Count = found
			}
			if b.add(entry, p) {
				seen++
			}
		}
		if b.next != nil {
			state.pending = current
			return nil
		}
	}
}

type lineScanner struct {
	reader  *bufio.Reader
	scratch []byte
}

func (s *lineScanner) scan(ctx context.Context, e *Engine, file *os.File, maxBytes int64, match func(int, []byte)) (binary, large bool, err error) {
	reader := s.reader
	reader.Reset(countedReader{e, file})
	scratch := s.scratch[:0]
	defer func() { s.scratch = scratch[:0] }()
	total := int64(0)
	lineNumber := 0
	for {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		fragment, err := reader.ReadSlice('\n')
		total += int64(len(fragment))
		if total > maxBytes {
			return false, true, nil
		}
		if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
			return false, false, err
		}
		if err == bufio.ErrBufferFull {
			scratch = append(scratch, fragment...)
			continue
		}
		line := fragment
		if len(scratch) > 0 {
			scratch = append(scratch, fragment...)
			line = scratch
		}
		if len(line) > 0 {
			lineNumber++
			if bytes.IndexByte(line, 0) >= 0 || !utf8.Valid(line) {
				binary = true
			}
			if !binary {
				if line[len(line)-1] == '\n' {
					line = bytes.TrimSuffix(line[:len(line)-1], []byte{'\r'})
				}
				match(lineNumber, line)
			}
		}
		scratch = scratch[:0]
		if err == io.EOF {
			return binary, false, nil
		}
	}
}

func sourceOf(info os.FileInfo) source {
	s := info.Sys().(*syscall.Stat_t)
	return source{Dev: uint64(s.Dev), Inode: uint64(s.Ino), Size: info.Size(), Modified: info.ModTime().UnixNano()}
}

func (e *Engine) readPage(ctx context.Context, q Query, root string, state *liveState, b *builder) error {
	if state.file == nil {
		f, err := e.openFile(root)
		if err != nil {
			return err
		}
		state.file = f
		state.reader = bufio.NewReaderSize(countedReader{e, f}, 32<<10)
	}
	e.stats.Stats++
	info, err := state.file.Stat()
	if err != nil {
		return err
	}
	identity := sourceOf(info)
	if state.position.Source != nil && *state.position.Source != identity {
		return fmt.Errorf("read source changed; restart the query")
	}
	if e.strategy == "live" && state.position.Source != nil {
		current, err := e.stat(root)
		if err != nil || sourceOf(current) != identity {
			return fmt.Errorf("read source changed; restart the query")
		}
	}
	lineNumber := 1
	offset := int64(0)
	var scratch []byte
	defer func() { state.readByte = offset }()
	if e.strategy != "rescan" && state.position.Source != nil {
		offset, lineNumber = state.position.Byte, state.position.Line
		if e.strategy != "live" || state.readByte != offset {
			if _, err := state.file.Seek(offset, io.SeekStart); err != nil {
				return err
			}
			state.reader.Reset(countedReader{e, state.file})
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(b.page.Entries) == b.limit {
			if _, err := state.reader.Peek(1); err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
			b.next = &position{Line: lineNumber, Byte: offset, Offset: uint64(lineNumber - 1), Source: &identity}
			return nil
		}
		start := offset
		data := scratch[:0]
		seen := false
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			fragment, readErr := state.reader.ReadSlice('\n')
			offset += int64(len(fragment))
			seen = seen || len(fragment) > 0
			keep := e.strategy != "rescan" || uint64(lineNumber-1) >= state.position.Offset
			if keep {
				if len(data)+len(fragment) > q.MaxBytes+2 {
					if len(b.page.Entries) > 0 {
						b.next = &position{Line: lineNumber, Byte: start, Offset: uint64(lineNumber - 1), Source: &identity}
						return nil
					}
					return fmt.Errorf("read line exceeds output budget")
				}
				data = append(data, fragment...)
			}
			if readErr == bufio.ErrBufferFull {
				continue
			}
			if readErr != nil && readErr != io.EOF {
				return readErr
			}
			break
		}
		if !seen {
			return nil
		}
		if e.strategy == "rescan" && uint64(lineNumber-1) < state.position.Offset {
			lineNumber++
			continue
		}
		if len(data) > 0 && data[len(data)-1] == '\n' {
			data = bytes.TrimSuffix(data[:len(data)-1], []byte{'\r'})
		}
		if !utf8.Valid(data) {
			return fmt.Errorf("read line is not valid UTF-8")
		}
		p := position{Line: lineNumber, Byte: start, Offset: uint64(lineNumber - 1), Source: &identity}
		if !b.add(Entry{Path: q.Path, Line: lineNumber, Text: string(data)}, p) {
			return nil
		}
		scratch = data[:0]
		lineNumber++
	}
}
