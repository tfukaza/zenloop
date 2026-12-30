package chatcompletions

import (
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

// reservedKeys lists request fields that ZenLoop writes or forbids. Both
// adapters reject the whole list, including Mercury's diffusing and realtime.
var reservedKeys = []string{
	"model", "messages", "tools", "max_tokens", "max_completion_tokens", "stream", "stream_options",
	"diffusing", "realtime", "n", "extra_body", "store", "background", "previous_response_id", "conversation",
}

// FreezeOptions snapshots typed options and their extensions as request fields.
// It rejects an extension that names a field ZenLoop owns.
func FreezeOptions(options any, extra map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	return wire.Options(options, extra, reservedKeys...)
}

// MarshalToolChoice encodes auto, none, or required as a string and a named
// function as an object.
func MarshalToolChoice(kind, name string) ([]byte, error) {
	if kind == "function" {
		if name == "" {
			return nil, fmt.Errorf("function tool choice requires a name")
		}
		return json.Marshal(struct {
			Type     string            `json:"type"`
			Function map[string]string `json:"function"`
		}{Type: "function", Function: map[string]string{"name": name}})
	}
	if name != "" {
		return nil, fmt.Errorf("tool name requires function choice")
	}
	switch kind {
	case "auto", "none", "required":
		return json.Marshal(kind)
	default:
		return nil, fmt.Errorf("unsupported tool choice %q", kind)
	}
}
