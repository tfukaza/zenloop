package sdk

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
)

func TestTranscriptFileClosesWithSession(t *testing.T) {
	session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	file := session.transcript.file
	if _, err := file.Stat(); err != nil {
		t.Fatalf("transcript was not open: %v", err)
	}
	if err := session.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("transcript remained open after session close: %v", err)
	}
	if err := session.Close(context.Background()); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
}

func TestBlockedTranscriptWriteAllowsInspectionAndShutdownDeadline(t *testing.T) {
	for _, mode := range []string{"idle edit", "run"} {
		t.Run(mode, func(t *testing.T) {
			session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = session.Close(ctx)
			})
			if err := session.EditContext(context.Background(), func(ctx ContextEditContext) error {
				e := ctx.Editor
				_, err := e.AppendUser("retained before blocked write")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = reader.Close()
				_ = writer.Close()
			})
			if err := session.transcript.file.Close(); err != nil {
				t.Fatal(err)
			}
			session.transcript.file = writer
			session.transcript.buffer = nil
			completed := make(chan error, 1)
			payload := strings.Repeat("blocked transcript payload ", 1<<16)
			if mode == "idle edit" {
				go func() {
					completed <- session.EditContext(context.Background(), func(ctx ContextEditContext) error {
						e := ctx.Editor
						_, err := e.AppendUser(payload)
						return err
					})
				}()
			} else {
				run, err := StartTaskForTest(session, payload)
				if err != nil {
					t.Fatal(err)
				}
				go func() { _, err := run.Wait(context.Background()); completed <- err }()
			}
			if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
				t.Fatalf("transcript writer did not start: %v", err)
			}
			observed := make(chan ContextWindow, 1)
			go func() { observed <- session.ContextWindow() }()
			select {
			case window := <-observed:
				if window.Len() != 1 || window.At(0).Message.Text() != "retained before blocked write" {
					t.Fatal("uncommitted message entered inspection snapshot")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("blocked transcript I/O prevented inspection")
			}
			closeCtx, cancelClose := context.WithTimeout(context.Background(), 25*time.Millisecond)
			defer cancelClose()
			closed := make(chan error, 1)
			go func() { closed <- session.Close(closeCtx) }()
			select {
			case err := <-closed:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("close ignored pending transcript work: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("close could not observe its deadline during transcript I/O")
			}
			if _, err := writer.Stat(); err != nil {
				t.Fatalf("close released file before pending work finished: %v", err)
			}
			drained := make(chan error, 1)
			go func() { _, err := io.Copy(io.Discard, reader); drained <- err }()
			joinCtx, cancelJoin := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelJoin()
			if err := session.Close(joinCtx); err != nil {
				t.Fatalf("close after releasing writer: %v", err)
			}
			select {
			case err := <-completed:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("shutdown did not cancel owned work: %v", err)
				}
			case <-joinCtx.Done():
				t.Fatal("owned work did not finish")
			}
			if _, err := writer.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("joined session retained transcript file: %v", err)
			}
			select {
			case err := <-drained:
				if err != nil {
					t.Fatal(err)
				}
			case <-joinCtx.Done():
				t.Fatal("transcript reader did not finish after file close")
			}
			if err := session.Close(joinCtx); err != nil {
				t.Fatalf("repeated joined close: %v", err)
			}
		})
	}
}

func TestTranscriptCloseFailureStillClosesWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/input", []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	session, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{WorkingDir: dir, TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	files := session.session.files
	if err := session.transcript.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(context.Background()); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("close did not report transcript error: %v", err)
	}
	if f, err := files.OpenRead("input"); !errors.Is(err, os.ErrClosed) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("workspace remained open after transcript failure: %v", err)
	}
}
