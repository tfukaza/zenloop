package lifecycle_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

// A session that fails to open leaves no transcript file behind.
func TestFailedSessionOpenLeavesNoTranscript(t *testing.T) {
	unavailable := errors.New("broker unavailable")
	refusing := &testkit.InboxHooks{}
	refusing.OnRegister(func(context.Context, string) error { return unavailable })
	transcripts := t.TempDir()
	_, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "root")}},
		sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: transcripts, Messaging: testkit.HookedBroker{Broker: testkit.LifecycleBroker(t), Hooks: refusing}})
	if !errors.Is(err, unavailable) {
		t.Fatalf("open with a failing broker: %v", err)
	}
	var files []string
	if err := filepath.WalkDir(transcripts, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("failed open left transcript files: %v", files)
	}
}
