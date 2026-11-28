// Package sessionlog stores durable, project-local JSON Lines journals for Zenloop Code.
package sessionlog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

const (
	version = 1
	suffix  = ".jsonl"
)

// ErrBusy means another owner holds the project journals open.
var ErrBusy = errors.New("project session store is busy")

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

type header struct {
	Version int             `json:"version"`
	ID      string          `json:"id"`
	Payload json.RawMessage `json:"payload"`
}

// Store owns a project's journals and its process lock. Its methods are safe
// for concurrent use. Close releases the lock.
type Store struct {
	mu        sync.Mutex
	dir       string
	lock      *os.File
	validated map[string]int64
}

// Open acquires the sole writer lock for the canonical project path.
func Open(project string) (*Store, error) {
	path, err := filepath.Abs(project)
	if err != nil {
		return nil, fmt.Errorf("project path: %w", err)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("project path: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("project path: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("project path is not a directory: %s", path)
	}
	state, err := stateDir()
	if err != nil {
		return nil, err
	}
	projectDir := filepath.Join(state, "projects", fmt.Sprintf("%x", sha256.Sum256([]byte(path))))
	dir := filepath.Join(projectDir, "sessions")
	if err := makeStateDir(dir); err != nil {
		return nil, fmt.Errorf("create project state: %w", err)
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("open project state: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("private project session directory required: %s", dir)
	}
	lock, err := acquireLock(filepath.Join(dir, ".lock"))
	if err != nil {
		return nil, fmt.Errorf("project session store %s: %w", path, err)
	}
	return &Store{dir: dir, lock: lock, validated: make(map[string]int64)}, nil
}

// Close releases the project lock. Subsequent operations return os.ErrClosed.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	return err
}

// Create publishes a new journal with its first record. An existing ID
// returns os.ErrExist and keeps the original journal intact.
func (s *Store) Create(id string, payload json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(id)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(header{Version: version, ID: id, Payload: payload})
	if err != nil {
		return fmt.Errorf("encode session %s header: %w", id, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = os.ErrExist
		}
		return fmt.Errorf("create session %s: %w", id, err)
	}
	temp, err := os.CreateTemp(s.dir, ".session-*")
	if err != nil {
		return fmt.Errorf("create session %s: %w", id, err)
	}
	defer os.Remove(temp.Name())
	line := append(raw, '\n')
	err = writeRecord(temp, line)
	if err := errors.Join(err, temp.Close()); err != nil {
		return fmt.Errorf("write session %s header: %w", id, err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("publish session %s: %w", id, err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("sync session %s directory: %w", id, err)
	}
	s.validated[id] = int64(len(line))
	return nil
}

// Append commits one record. An unterminated suffix from an interrupted
// write is discarded before the next record is appended.
func (s *Store) Append(id string, payload json.RawMessage) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(id)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode session %s record: %w", id, err)
	}
	file, err := openFile(path, os.O_RDWR)
	if err != nil {
		return fmt.Errorf("open session %s journal: %w", id, err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	offset, err := s.appendOffset(id, file)
	if err != nil {
		return err
	}
	line := append(raw, '\n')
	if err := writeRecord(file, line); err != nil {
		delete(s.validated, id)
		return fmt.Errorf("append session %s journal: %w", id, errors.Join(err, file.Truncate(offset), file.Sync()))
	}
	s.validated[id] = offset + int64(len(line))
	return nil
}

func (s *Store) appendOffset(id string, file *os.File) (int64, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	offset, validated := s.validated[id]
	if !validated || offset != info.Size() {
		offset, err = scanJournal(context.Background(), file, id, nil)
		if err != nil {
			return 0, err
		}
		if offset != info.Size() {
			if err := file.Truncate(offset); err != nil {
				return 0, fmt.Errorf("repair session %s journal: %w", id, err)
			}
		}
	}
	return file.Seek(offset, io.SeekStart)
}

// Read returns all complete records in order, including the initial payload.
// It rejects a malformed complete record, even if that record is the last line.
func (s *Store) Read(id string) ([]json.RawMessage, error) {
	var records []json.RawMessage
	err := s.Visit(context.Background(), id, func(record json.RawMessage) error {
		records = append(records, record)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

// Visit reads complete records in order, stopping at cancellation or a visitor error.
func (s *Store) Visit(ctx context.Context, id string, visit func(json.RawMessage) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(id)
	if err != nil {
		return err
	}
	file, err := openFile(path, os.O_RDONLY)
	if err != nil {
		return fmt.Errorf("open session %s journal: %w", id, err)
	}
	defer file.Close()
	_, err = scanJournal(ctx, file, id, visit)
	return err
}

// List returns the IDs of published session files in lexical order.
func (s *Store) List() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil, os.ErrClosed
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		id, hasSuffix := strings.CutSuffix(entry.Name(), suffix)
		if entry.Type().IsRegular() && hasSuffix && validID.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *Store) path(id string) (string, error) {
	if s.lock == nil {
		return "", os.ErrClosed
	}
	if !validID.MatchString(id) {
		return "", fmt.Errorf("invalid session ID %q", id)
	}
	return filepath.Join(s.dir, id+suffix), nil
}

func scanJournal(ctx context.Context, file *os.File, id string, visit func(json.RawMessage) error) (int64, error) {
	reader := bufio.NewReader(file)
	var offset int64
	for number := 1; ; number++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) && offset != 0 {
			return offset, nil
		}
		if err != nil {
			return 0, fmt.Errorf("read session %s journal record %d: %w", id, number, err)
		}
		offset += int64(len(line))
		record := json.RawMessage(bytes.TrimSpace(line))
		if number == 1 {
			record, err = decodeHeader(id, record)
			if err != nil {
				return 0, err
			}
		} else if !json.Valid(record) {
			return 0, fmt.Errorf("malformed session %s journal record %d", id, number)
		}
		if visit != nil {
			if err := visit(record); err != nil {
				return 0, err
			}
		}
	}
}

func decodeHeader(id string, raw json.RawMessage) (json.RawMessage, error) {
	var h header
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("decode session %s header: %w", id, err)
	}
	if h.Version != version {
		return nil, fmt.Errorf("unsupported session %s journal version %d", id, h.Version)
	}
	if h.ID != id || h.Payload == nil {
		return nil, fmt.Errorf("invalid session %s journal header", id)
	}
	return h.Payload, nil
}

func writeRecord(file *os.File, line []byte) error {
	n, err := file.Write(line)
	if err != nil {
		return err
	}
	if n != len(line) {
		return io.ErrShortWrite
	}
	return file.Sync()
}

func stateDir() (string, error) {
	if override := os.Getenv("ZENLOOP_STATE_DIR"); override != "" {
		if !filepath.IsAbs(override) {
			return "", errors.New("ZENLOOP_STATE_DIR must be an absolute path")
		}
		return override, nil
	}
	if runtime.GOOS == "darwin" {
		config, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("resolve Zenloop state directory: %w", err)
		}
		return filepath.Join(config, "zenloop"), nil
	}
	if state := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(state) {
		return filepath.Join(state, "zenloop"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve Zenloop state directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", "zenloop"), nil
}

func makeStateDir(path string) error {
	err := os.Mkdir(path, 0700)
	if err == nil {
		return syncDir(filepath.Dir(path))
	}
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := makeStateDir(filepath.Dir(path)); err != nil {
		return err
	}
	return makeStateDir(path)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
