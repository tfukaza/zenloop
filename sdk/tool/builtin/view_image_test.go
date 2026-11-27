package builtin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestViewImageEnabledAndBounded(t *testing.T) {
	dir := t.TempDir()
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	os.WriteFile(filepath.Join(dir, "capture.dat"), b.Bytes(), 0600)
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	c := tool.Context{Context: context.Background(), Files: files, Agent: &agentctx.Agent{}}
	args := json.RawMessage(`{"path":"capture.dat"}`)
	if _, err = (builtin.ViewImage{}).Execute(c, args); err == nil {
		t.Fatal("disabled image accepted")
	}
	c.Agent.Parameters.Images = true
	result, err := (builtin.ViewImage{}).Execute(c, args)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || result.Content[0].Image.Width() != 3 {
		t.Fatalf("bad image: %v", result)
	}
	if _, err = (builtin.ViewImage{MaxBytes: int64(b.Len() - 1)}).Execute(c, args); err == nil {
		t.Fatal("oversized image accepted")
	}
	read, err := (builtin.ReadFile{}).Run(c, builtin.ReadFileInput{Path: "capture.dat"})
	if err != nil || !strings.Contains(read.Text, "view_image") {
		t.Fatalf("read=%v %v", read, err)
	}
}
