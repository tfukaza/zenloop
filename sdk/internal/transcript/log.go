// Package transcript writes append-only agent transcript records.
package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Log buffers writes and retains the first write or flush failure. Its owner
// serializes operations and joins active writers before closing it.
type Log struct {
	path   string
	file   io.WriteCloser
	buffer *bufio.Writer
	err    error
}

// Open creates a new transcript at path, refusing to overwrite an existing one.
func Open(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	return New(path, file), nil
}

// New takes ownership of a transcript writer.
func New(path string, file io.WriteCloser) *Log {
	return &Log{path: path, file: file}
}

// Path returns the location of the transcript.
func (l *Log) Path() string { return l.path }

// Write encodes a record into the buffer.
func (l *Log) Write(record any) error {
	if l.err != nil {
		return l.err
	}
	if l.buffer == nil {
		l.buffer = bufio.NewWriterSize(l.file, 16<<10)
	}
	if err := json.NewEncoder(l.buffer).Encode(record); err != nil {
		l.err = fmt.Errorf("transcript: %w", err)
	}
	return l.err
}

// Flush writes buffered records to the underlying file.
func (l *Log) Flush() error {
	if l.buffer != nil {
		if err := l.buffer.Flush(); err != nil && l.err == nil {
			l.err = fmt.Errorf("transcript: %w", err)
		}
	}
	return l.err
}

// Close flushes the last records and closes an open transcript.
func (l *Log) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	return errors.Join(l.Flush(), file.Close())
}
