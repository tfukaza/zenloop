package providerutil

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/model"
)

// MetadataFields projects optional diagnostics from an already decoded envelope.
func MetadataFields(obj map[string]json.RawMessage) model.Metadata {
	var m model.Metadata
	_ = json.Unmarshal(obj["id"], &m.ResponseID)
	_ = json.Unmarshal(obj["model"], &m.Model)
	_ = json.Unmarshal(obj["service_tier"], &m.ServiceTier)
	for _, k := range []string{"stop_reason", "status"} {
		if m.StopReason == "" {
			_ = json.Unmarshal(obj[k], &m.StopReason)
		}
	}
	if len(obj["reasoning"]) > 0 {
		var r struct {
			Context string `json:"context"`
		}
		_ = json.Unmarshal(obj["reasoning"], &r)
		m.ReasoningContext = r.Context
	}
	m.PromptCacheDiagnostics = append(json.RawMessage(nil), obj["prompt_cache_diagnostics"]...)
	m.InputTransformations = append(json.RawMessage(nil), obj["input_transformations"]...)
	return m
}
