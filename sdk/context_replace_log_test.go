package sdk

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestReplaceWritesOneMutationBeforeChangingHistory(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "write failure"}[fail], func(t *testing.T) {
			s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			a := s
			if err := a.EditContext(t.Context(), func(c ContextEditContext) error { _, err := c.Editor.AppendUser("original archived"); return err }); err != nil {
				t.Fatal(err)
			}
			if fail {
				if err := a.transcript.file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			err = a.EditContext(t.Context(), func(c ContextEditContext) error {
				return c.Editor.Replace(NewContextWindow(ContextWindowInput{Messages: []ContextMessage{{Kind: "application.checkpoint", Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "checkpoint"})}}}))
			})
			if fail {
				if history := a.History(); err == nil || history.Len() != 1 || history.At(0).Text() != "checkpoint" {
					t.Fatalf("flush failure lost accepted replacement: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(a.transcript.path)
			if err != nil {
				t.Fatal(err)
			}
			replacements := 0
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				var record transcriptRecord
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if record.Kind == "replace" {
					replacements++
					if len(record.Messages) != 1 || record.Messages[0].ID == "" || record.Messages[0].Kind != "application.checkpoint" {
						t.Fatalf("incomplete replacement record: %+v", record)
					}
				}
			}
			if replacements != 1 || !strings.Contains(string(raw), "original archived") {
				t.Fatal("missing original or duplicate mutation")
			}
		})
	}
}

func TestDeletionReleasesObservedRequest(t *testing.T) {
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	a := s
	task, err := StartTaskForTest(s, "retained input")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.observation == nil {
		t.Fatal("missing observation")
	}
	if err := a.Delete(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.observation != nil {
		t.Fatal("deleted agent retained model request")
	}
}
