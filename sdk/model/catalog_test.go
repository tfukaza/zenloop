package model_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestUsableInputTokens(t *testing.T) {
	for _, tc := range []struct {
		name   string
		info   model.ModelInfo
		output int
		want   int64
	}{
		{"unknown", model.ModelInfo{}, 1000, 0},
		{"input only", model.ModelInfo{ContextWindowTokens: 9000}, 1500, 9000},
		{"shared", model.ModelInfo{ContextWindowTokens: 9000, SharesContextWithOutput: true}, 1500, 7500},
		{"independent input cap", model.ModelInfo{ContextWindowTokens: 9000, MaxInputTokens: 6000, SharesContextWithOutput: true}, 1500, 6000},
		{"shared limit below input cap", model.ModelInfo{ContextWindowTokens: 9000, MaxInputTokens: 6000, SharesContextWithOutput: true}, 4000, 5000},
		{"budget exhausted", model.ModelInfo{ContextWindowTokens: 9000, MaxInputTokens: 6000, SharesContextWithOutput: true}, 9000, 0},
		{"input cap alone", model.ModelInfo{MaxInputTokens: 6000}, 1000, 6000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.info.UsableInputTokens(tc.output); got != tc.want {
				t.Fatalf("usable input tokens = %d, want %d", got, tc.want)
			}
		})
	}
}
