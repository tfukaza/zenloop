package sandbox

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestScriptsUseReadAndSearch(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if _, err := files.WriteText(ctx, "main.go", "package sample\nvar target = 1\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := files.WriteText(ctx, "pages.txt", strings.Repeat("x\n", 2001)); err != nil {
		t.Fatal(err)
	}
	if _, err := files.WriteText(ctx, "two.txt", "hit\nhit\n"); err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t: t}, Tools: []tool.Tool{builtin.ReadFile{}, builtin.Search{}, builtin.Glob{}}})
	if err != nil {
		t.Fatal(err)
	}
	source := `from zenloop_tools import tools
catalog={entry["name"]:entry for entry in tools.list()}
assert set(catalog)=={"read","search","glob"}
assert "next_line" in catalog["read"]["output_schema"]["properties"]
for name in ("read","search","glob"):
    assert "cursor" in catalog[name]["parameters"]["properties"]
    assert "next_cursor" in catalog[name]["output_schema"]["properties"]
read=tools.call("read",{"path":"main.go","start_line":2,"end_line":2})
assert read["text"]=="2: var target = 1\n" and read["next_line"] is None
found=tools.call("search",{"pattern":"target","glob":"**/*.go"})
assert found["matches"]==[{"path":"main.go","line":2,"text":"var target = 1"}]
assert tools.call("glob",{"pattern":"**/*.go"})=={"paths":["main.go"],"truncated":False,"next_cursor":None}
first=tools.call("read",{"path":"pages.txt"})
assert first["end_line"]==2000 and first["next_cursor"] is not None
last=tools.call("read",{"path":"pages.txt","cursor":first["next_cursor"]})
assert last["text"]=="2001: x\n" and last["next_cursor"] is None
first=tools.call("search",{"pattern":"hit","path":"two.txt","limit":1})
assert first["matches"]==[{"path":"two.txt","line":1,"text":"hit"}]
last=tools.call("search",{"pattern":"hit","path":"two.txt","limit":1,"cursor":first["next_cursor"]})
assert last["matches"]==[{"path":"two.txt","line":2,"text":"hit"}] and last["next_cursor"] is None
first=tools.call("glob",{"pattern":"*.txt","limit":1})
assert first["paths"]==["pages.txt"] and first["next_cursor"] is not None
last=tools.call("glob",{"pattern":"*.txt","limit":1,"cursor":first["next_cursor"]})
assert last["paths"]==["two.txt"] and last["next_cursor"] is None
print("passed")`
	input, _ := json.Marshal(map[string]any{"code": source})
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, input)
	if err != nil {
		t.Fatalf("data=%v err=%v", data, err)
	}
	var out builtin.ShellOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "passed\n" || out.Stderr != "" || out.ExitCode != 0 {
		t.Fatalf("script output: %+v", out)
	}
}
