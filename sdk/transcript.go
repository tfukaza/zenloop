package sdk

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tfukaza/zenloop/sdk/model"
)

// contextMutation records only new messages or the IDs affected by a structural edit.
type contextMutation struct {
	Kind       string           `json:"kind"`
	Message    *ContextMessage  `json:"message,omitempty"`
	MessageIDs []MessageID      `json:"message_ids,omitempty"`
	Before     MessageID        `json:"before,omitempty"`
	Messages   []ContextMessage `json:"messages,omitempty"`
}

type transcriptRecord struct {
	Version   int    `json:"version"`
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id"`
	TaskID    string `json:"task_id,omitempty"`
	contextMutation
	ModelCall int               `json:"model_call,omitempty"`
	Count     *model.TokenCount `json:"count,omitempty"`
}

// transcriptLog buffers records under task/edit ownership. Boundary flushes report
// failures after accepted in-memory changes; Close joins owned work before flushing.
type transcriptLog struct {
	path   string
	file   *os.File
	buffer *bufio.Writer
	err    error
}

func (a *Session) openTranscript(dir string) error {
	if dir == "" {
		return nil
	}
	dir = filepath.Join(dir, a.session.id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("transcript: %w", err)
	}
	path := filepath.Join(dir, a.id+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("transcript: %w", err)
	}
	a.transcript = &transcriptLog{path: path, file: file}
	if err := a.transcript.write(a.record(contextMutation{Kind: "created"})); err != nil {
		_ = a.closeTranscript()
		return err
	}
	if len(a.history.nodes) != 0 {
		snapshot := a.history.snapshot()
		if err := a.transcript.write(a.record(contextMutation{Kind: "replace", Messages: snapshot.messages})); err != nil {
			_ = a.closeTranscript()
			return err
		}
	}
	if err := a.transcript.flush(); err != nil {
		_ = a.closeTranscript()
		return err
	}
	return nil
}

// record captures identity while the working state is locked or not yet published.
func (a *Session) record(change contextMutation) transcriptRecord {
	record := transcriptRecord{Version: 1, SessionID: a.session.id, AgentID: a.id, contextMutation: change}
	if a.active != nil {
		record.TaskID = a.active.id
	}
	return record
}

// logTokenCount writes request metadata without retaining its messages or notices.
func (a *Session) logTokenCount(call int, count model.TokenCount) error {
	a.mu.Lock()
	log := a.transcript
	record := a.record(contextMutation{Kind: "token_count"})
	a.mu.Unlock()
	if log == nil {
		return nil
	}
	record.ModelCall, record.Count = call, &count
	return log.write(record)
}

func (l *transcriptLog) write(record transcriptRecord) error {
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

func (l *transcriptLog) flush() error {
	if l.buffer != nil {
		if err := l.buffer.Flush(); err != nil && l.err == nil {
			l.err = fmt.Errorf("transcript: %w", err)
		}
	}
	return l.err
}

func (a *Session) flushTranscript() error {
	if a.transcript == nil {
		return nil
	}
	err := a.transcript.flush()
	if err != nil {
		a.mu.Lock()
		a.failed = true
		a.rejectPending(ErrAgentFailed)
		a.mu.Unlock()
	}
	return err
}

// closeTranscript runs only after the session has joined its task and editing work.
func (a *Session) closeTranscript() error {
	if a.transcript == nil || a.transcript.file == nil {
		return nil
	}
	file := a.transcript.file
	a.transcript.file = nil
	return errors.Join(a.transcript.flush(), file.Close())
}
