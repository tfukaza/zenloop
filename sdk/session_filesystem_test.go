package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestSessionFilesystemAndToolContext(t *testing.T) {
	wait, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	launchDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	outside := filepath.Join(parent, "outside")
	written := filepath.Join(parent, "written")
	if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	var sessions []*sdk.Session
	for _, name := range []string{"first", "second"} {
		dir := filepath.Join(parent, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "input"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		var session *sdk.Session
		step := 0
		selected := modelFunc(func(_ context.Context, request model.Request) (model.Response, error) {
			step++
			if step%2 == 1 {
				return batch(call("inspect", "inspect"), model.NewToolCall(model.ToolCallInput{ID: "read", Name: "read", Arguments: json.RawMessage(`{"path":"../outside"}`)}), model.NewToolCall(model.ToolCallInput{ID: "write", Name: "write", Arguments: json.RawMessage(`{"path":"../written","content":"changed"}`)})), nil
			}
			results := request.Messages().At(request.Messages().Len() - 1).ToolResults()
			if results.Len() != 3 || (results.At(0).HasError()) || resultText(results.At(0)) != name || (results.At(1).HasError()) || (results.At(2).HasError()) {
				return model.Response{}, fmt.Errorf("unexpected tool results: %+v", results)
			}
			return completion("done"), nil
		})
		inspect := tooltest.Fixture{Spec: spec("inspect"), Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			if _, ok := ctx.Deadline(); !ok || !strings.HasPrefix(ctx.CallID, "inspect-") || ctx.Agent == nil || ctx.Agent.Session == nil || ctx.Files == nil {
				return nil, errors.New("missing tool context")
			}
			if ctx.Agent.ID != session.ID() || ctx.Agent.Name != name || ctx.Agent.Parameters.MaxModelCalls != 32 || ctx.Agent.Session.ID != session.ID() || ctx.Agent.Session.WorkingDir != dir || ctx.Files.WorkingDir() != dir {
				return nil, fmt.Errorf("incorrect agent/session metadata: %+v", ctx.Agent)
			}
			ctx.Agent.ID, ctx.Agent.Name = "mutated", "mutated"
			ctx.Agent.Session.ID, ctx.Agent.Session.WorkingDir = "mutated", "mutated"
			value, err := ctx.Files.ReadText(ctx, "input", 0)
			return tool.Text(value), err
		}}
		session, err = sdk.NewSession(t.Context(), &sdk.Agent{Name: name, Tools: []tool.Tool{inspect, builtin.ReadFile{}, builtin.WriteFile{}}, Parameters: agentctx.AgentParameters{Model: selected}}, sdk.SessionConfig{WorkingDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close(context.Background()) })
		sessions = append(sessions, session)
	}
	outcomes := make(chan error, len(sessions))
	for _, session := range sessions {
		go func() {
			for range 2 {
				run, err := sdk.StartTaskForTest(session, "inspect")
				if err == nil {
					_, err = run.Wait(wait)
				}
				if err != nil {
					outcomes <- err
					return
				}
			}
			outcomes <- nil
		}()
	}
	for range sessions {
		select {
		case err := <-outcomes:
			if err != nil {
				t.Fatal(err)
			}
		case <-wait.Done():
			t.Fatal("sessions did not finish")
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "unchanged" {
		t.Fatalf("outside input: %q, %v", data, err)
	}
	if data, err := os.ReadFile(written); err != nil || string(data) != "changed" {
		t.Fatalf("outside output: %q, %v", data, err)
	}
	if cwd, err := os.Getwd(); err != nil || cwd != launchDir {
		t.Fatalf("session changed process cwd: %q, %v", cwd, err)
	}
}

func TestSessionCloseJoinsToolsBeforeClosingFilesystem(t *testing.T) {
	wait, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input"), []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	entered := make(chan *workspace.FS, 1)
	release := make(chan struct{})
	var unblock sync.Once
	session, err := sdk.NewSession(t.Context(), &sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{Spec: spec("hold"), Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
			entered <- ctx.Files
			<-release
			return nil, ctx.Err()
		}}}, Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return batch(call("hold", "hold")), nil })},
	}, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unblock.Do(func() { close(release) }); _ = session.Close(context.Background()) })
	if _, err := sdk.StartTaskForTest(session, "hold"); err != nil {
		t.Fatal(err)
	}
	var files *workspace.FS
	select {
	case files = <-entered:
	case <-wait.Done():
		t.Fatal("tool did not start")
	}
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := session.Close(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close while tool running: %v", err)
	}
	if got, err := files.ReadText(context.Background(), "input", 0); err != nil || got != "retained" {
		t.Fatalf("filesystem closed before tool cleanup: %q, %v", got, err)
	}
	unblock.Do(func() { close(release) })
	closed := make(chan error, 8)
	for range 8 {
		go func() { closed <- session.Close(context.Background()) }()
	}
	for range 8 {
		select {
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
		case <-wait.Done():
			t.Fatal("close did not finish")
		}
	}
	if _, err := files.ReadText(context.Background(), "input", 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("filesystem remained open after close: %v", err)
	}
}

func TestSessionRejectsInvalidSkillSetup(t *testing.T) {
	for _, name := range []string{"duplicate loader"} {
		t.Run(name, func(t *testing.T) {
			setup := sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
					t.Error("model invoked during invalid setup")
					return completion("unexpected"), nil
				})},
				Skills: []skill.Definition{{Name: "example", Description: "Example", Path: "skills/example/SKILL.md"}},
			}
			setup.Tools = []tool.Tool{tooltest.Fixture{Spec: spec("load_skill")}}
			session, err := sdk.NewSession(t.Context(), &setup, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err == nil {
				_ = session.Close(context.Background())
				t.Fatal("invalid skill setup accepted")
			}
			var configError *sdk.ConfigError
			if !errors.As(err, &configError) {
				t.Fatalf("setup error: %v", err)
			}
		})
	}
}

func TestSessionFilesUsesDirectoryPathUntilClose(t *testing.T) {
	parent := t.TempDir()
	original := filepath.Join(parent, "workspace")
	if err := os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(original, "identity"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(),

		&sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
			t.Error("filesystem inspection invoked the model")
			return completion("unexpected"), nil
		})}}, sdk.SessionConfig{
			WorkingDir: original,
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	files := session.Files()
	if files == nil {
		t.Fatal("missing session filesystem")
	}
	if err := os.Rename(original, filepath.Join(parent, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(original, "identity"), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := session.Files().ReadText(t.Context(), "identity", 0); err != nil || got != "replacement" {
		t.Fatalf("session rebound to replacement: %q, %v", got, err)
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := files.ReadText(t.Context(), "identity", 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("borrowed filesystem survived session close: %v", err)
	}
}
