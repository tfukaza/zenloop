package providerbinding

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestBindToolSessionKeepsInitialProtocol(t *testing.T) {
	previous := map[string]string{"tools": "v1"}
	if _, _, err := BindToolSession(previous, model.ToolSessionBinding{Key: "tools", Value: "v2"}); err == nil {
		t.Fatal("changed protocol for an existing key")
	}
	next, added, err := BindToolSession(previous, model.ToolSessionBinding{Key: "discovery", Value: "v2"})
	if err != nil || !added || next["discovery"] != "v2" || next["tools"] != "v1" || len(previous) != 1 {
		t.Fatalf("new binding changed the original: next=%v original=%v error=%v", next, previous, err)
	}
}
