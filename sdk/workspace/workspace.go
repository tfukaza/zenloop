// Package workspace provides session-owned file operations relative to a working directory.
// Access permissions are determined by the process environment.
package workspace

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// DefaultMaxReadBytes is the default limit for ReadText, in bytes.
const DefaultMaxReadBytes int64 = 1 << 20

// FS holds one working directory shared by a session's tools. Its methods are safe
// for concurrent use; WriteText and UpdateText serialize with each other. The
// session owns Close. OpenRead returns a separate file owned by its caller.
type FS struct {
	stateMu sync.RWMutex
	closed  bool
	dir     string
	writeMu sync.Mutex
}

// Open resolves dir once without changing the process working directory and
// validates it. An empty dir selects the current working directory.
func Open(dir string) (*FS, error) {
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		dir = cwd
	}
	abs := dir
	if !filepath.IsAbs(dir) {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		abs = cwd + string(os.PathSeparator) + dir
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("working directory is not a directory: %s", abs)
	}
	return &FS{dir: abs}, nil
}

// WorkingDir returns the absolute directory selected by Open, even after Close.
func (f *FS) WorkingDir() string {
	if f == nil {
		return ""
	}
	return f.dir
}

// Close marks the filesystem closed. Already opened files remain caller-owned.
func (f *FS) Close() error {
	if f == nil {
		return nil
	}
	f.stateMu.Lock()
	defer f.stateMu.Unlock()
	f.closed = true
	return nil
}

func (f *FS) checkPath(name string) error {
	if f == nil {
		return &os.PathError{Op: "workspace", Path: name, Err: os.ErrClosed}
	}
	f.stateMu.RLock()
	defer f.stateMu.RUnlock()
	if f.closed || f.dir == "" {
		return &os.PathError{Op: "workspace", Path: name, Err: os.ErrClosed}
	}
	if name == "" {
		return &os.PathError{Op: "workspace", Path: name, Err: os.ErrInvalid}
	}
	return nil
}

// Resolve returns name unchanged when absolute, or anchored to the session directory.
// It preserves path components so the OS resolves symlinks and parent traversal.
func (f *FS) Resolve(name string) (string, error) {
	if err := f.checkPath(name); err != nil {
		return "", err
	}
	if filepath.IsAbs(name) {
		return name, nil
	}
	return f.dir + string(os.PathSeparator) + name, nil
}

// Stat follows symlinks using the session's path semantics.
func (f *FS) Stat(name string) (os.FileInfo, error) {
	resolved, err := f.Resolve(name)
	if err != nil {
		return nil, err
	}
	return os.Stat(resolved)
}

// OpenRead opens a regular file read-only. The caller must close the returned file.
func (f *FS) OpenRead(name string) (*os.File, error) {
	return f.openRegular(name, os.O_RDONLY, 0)
}

func (f *FS) openRegular(name string, flag int, perm os.FileMode) (*os.File, error) {
	if err := f.checkPath(name); err != nil {
		return nil, err
	}
	resolved, err := f.Resolve(name)
	if err != nil {
		return nil, err
	}
	file, err := open(resolved, flag&^os.O_TRUNC, perm)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", name)
	}
	if err == nil && flag&os.O_TRUNC != 0 {
		err = file.Truncate(0)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// ReadDir returns name's directory entries sorted by filename. The name must be
// relative to the working directory or absolute; "." selects the working directory.
func (f *FS) ReadDir(name string) ([]os.DirEntry, error) {
	if err := f.checkPath(name); err != nil {
		return nil, err
	}
	resolved, err := f.Resolve(name)
	if err != nil {
		return nil, err
	}
	file, err := open(resolved, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	entries, err := file.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// ReadText reads a bounded UTF-8 regular file. A zero maxBytes selects
// DefaultMaxReadBytes; negative and overflowing limits are invalid. Cancellation
// is checked before and after I/O; it cannot interrupt arbitrary filesystem I/O.
func (f *FS) ReadText(ctx context.Context, name string, maxBytes int64) (string, error) {
	if maxBytes == 0 {
		maxBytes = DefaultMaxReadBytes
	}
	if maxBytes < 1 || maxBytes == 1<<63-1 {
		return "", fmt.Errorf("invalid file-read limit")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	file, err := f.OpenRead(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return readText(ctx, file, maxBytes)
}

func readText(ctx context.Context, file *os.File, maxBytes int64) (string, error) {
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("file exceeds read limit of %d bytes", maxBytes)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("file is not valid UTF-8")
	}
	return string(data), nil
}

// WriteText creates or replaces a UTF-8 regular file, returning bytes written.
// Parent directories must exist. New files use mode 0644 subject to umask;
// existing modes are preserved. Writes serialize with UpdateText, are not atomic, and
// may have partial effects on error. Cancellation is checked before and after I/O.
func (f *FS) WriteText(ctx context.Context, name, content string) (int, error) {
	if !utf8.ValidString(content) {
		return 0, fmt.Errorf("content is not valid UTF-8")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := f.checkPath(name); err != nil {
		return 0, err
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	file, err := f.openRegular(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return 0, err
	}
	n, err := file.WriteString(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = ctx.Err()
	}
	return n, err
}

// UpdateText transforms one bounded UTF-8 regular file through the same open
// handle without creating it. Zero maxBytes selects DefaultMaxReadBytes. Both
// source and result must fit the limit. Validation and cancellation before the
// write leave the file unchanged; I/O failures may have partial effects. Existing
// permissions are preserved. Updates serialize with WriteText and other updates,
// but not external writers or reads. Transform must not call another write on
// this FS. Cancellation is checked around I/O and after acquiring write ownership.
func (f *FS) UpdateText(ctx context.Context, name string, maxBytes int64, transform func(string) (string, error)) (int, error) {
	if maxBytes == 0 {
		maxBytes = DefaultMaxReadBytes
	}
	if maxBytes < 1 || maxBytes == 1<<63-1 {
		return 0, fmt.Errorf("invalid file-read limit")
	}
	if transform == nil {
		return 0, fmt.Errorf("text transform is required")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := f.checkPath(name); err != nil {
		return 0, err
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	file, err := f.openRegular(name, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	before, err := readText(ctx, file, maxBytes)
	if err != nil {
		return 0, err
	}
	after, err := transform(before)
	if err != nil {
		return 0, err
	}
	if !utf8.ValidString(after) {
		return 0, fmt.Errorf("content is not valid UTF-8")
	}
	if int64(len(after)) > maxBytes {
		return 0, fmt.Errorf("result exceeds limit of %d bytes", maxBytes)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, err := file.WriteAt([]byte(after), 0)
	if err != nil {
		return n, err
	}
	if err := file.Truncate(int64(n)); err != nil {
		return n, err
	}
	if err := file.Close(); err != nil {
		return n, err
	}
	return n, ctx.Err()
}
