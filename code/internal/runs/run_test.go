package runs

import (
	"testing"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/workflow"
)

func TestRunStatusKeepsWireNames(t *testing.T) {
	for _, tc := range []struct {
		status workflow.Status
		run    api.RunStatus
		wire   string
	}{
		{workflow.Running, api.RunRunning, "running"},
		{workflow.Succeeded, api.RunSucceeded, "succeeded"},
		{workflow.Unsuccessful, api.RunUnsuccessful, "unsuccessful"},
		{workflow.Failed, api.RunFailed, "failed"},
		{workflow.Canceled, api.RunCanceled, "canceled"},
	} {
		if got := runStatus(tc.status); got != tc.run || string(got) != tc.wire {
			t.Errorf("runStatus(%q) = %q, want %q (%s)", tc.status, got, tc.run, tc.wire)
		}
	}
	if got := runStatus("paused"); got != api.RunFailed {
		t.Errorf("an unknown workflow status reached the wire as %q", got)
	}
}
