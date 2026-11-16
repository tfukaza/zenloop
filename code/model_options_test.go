package code

import "testing"

func TestModelOptionsSnapshotOwnership(t *testing.T) {
	type options struct {
		Enabled *bool
		Schema  map[string]any
		Data    []byte
	}
	enabled := true
	original := &options{Enabled: &enabled, Schema: map[string]any{"fields": []string{"first"}}, Data: []byte("old")}
	value, err := snapshotModelOptions(original)
	if err != nil {
		t.Fatal(err)
	}
	clone := value.(*options)
	enabled = false
	original.Schema["fields"].([]string)[0] = "changed"
	original.Data[0] = 'x'
	if !*clone.Enabled || clone.Schema["fields"].([]string)[0] != "first" || string(clone.Data) != "old" {
		t.Fatal("snapshot aliases caller")
	}
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	if _, err := snapshotModelOptions(cyclic); err == nil {
		t.Fatal("cyclic options accepted")
	}
	if _, err := snapshotModelOptions(func() {}); err == nil {
		t.Fatal("executable options accepted")
	}
}
