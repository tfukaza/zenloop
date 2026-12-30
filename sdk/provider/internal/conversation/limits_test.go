package conversation_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/provider/internal/conversation"
)

func TestValidateModelConfig(t *testing.T) {
	for _, tc := range []struct {
		name        string
		inputWindow int64
		modelID     string
		maxOutput   int
		want        int
		wantErr     string
	}{
		{name: "default output limit", modelID: "model", want: 4096},
		{name: "configured output limit", inputWindow: 1, modelID: "model", maxOutput: 7, want: 7},
		{name: "negative window reported first", inputWindow: -1, modelID: " ", maxOutput: -1, wantErr: "input context window must be nonnegative"},
		{name: "blank model reported before output limit", modelID: " \t", maxOutput: -1, wantErr: "model ID is required"},
		{name: "negative output limit", modelID: "model", maxOutput: -1, wantErr: "max output tokens must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := conversation.ValidateModelConfig(tc.inputWindow, tc.modelID, tc.maxOutput)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("limit = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}
