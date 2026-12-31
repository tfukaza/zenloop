package sdk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

type contentTool struct {
	image   model.Image
	release <-chan struct{}
	partial bool
}

func (contentTool) Definition() tool.Definition {
	return tool.Definition{Name: "content", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (t contentTool) Execute(c tool.Context, _ json.RawMessage) (tool.Result, error) {
	if t.release != nil {
		select {
		case <-t.release:
		case <-c.Done():
			return tool.Result{}, c.Err()
		}
	}
	var err error
	if t.partial {
		err = errors.New("partial failure")
	}
	parts := []model.ContentPart{{Text: "visible first"}, {Text: "visible second"}}
	if !t.image.Empty() {
		parts = append(parts, model.ContentPart{Image: t.image})
	}
	return tool.Result{Data: json.RawMessage(`{"secret":"retained-only"}`), Content: parts}, err
}

func TestToolContentThroughNativeHooksAndBackground(t *testing.T) {
	for _, background := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "background"}[background], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var target tool.Tool = contentTool{}
			var err error
			if background {
				target, err = tool.WithExecution(target, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
				if err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if calls == 1 {
					return deferredBatch(deferredCall("call", "content", `{}`)), nil
				}
				result := r.Messages().At(r.Messages().Len() - 1).ToolResults().At(0)
				if !background {
					if result.Data().String() != `{"secret":"retained-only"}` || result.Content()[0].Text != "visible first" || strings.Contains(result.Envelope(), "retained-only") {
						t.Error("native content/data lost")
					}
				}
				return deferredComplete(), nil
			})
			hooks := make(chan tool.Result, 1)
			a, err := NewSession(ctx, &Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{target}, Callbacks: AgentCallbacks{AfterTool: []tool.AfterCallCallback{func(c tool.CallResultContext) {
				// A call that never ran, or failed, has no content to hand on.
				if !c.Invoked || c.Err != nil {
					return
				}
				hooks <- c.Result.Clone()
				c.Result.Data[0] = '['
				c.Result.Content[0].Text = "mutated"
			}}}}, SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(context.Background())
			if background {
				run, err := a.StartTool("content", json.RawMessage(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				first, err := run.Wait(ctx)
				if err != nil {
					t.Fatal(err)
				}
				first.Data[0] = '['
				first.Content[0].Text = "changed"
				second, err := run.Wait(ctx)
				if err != nil || string(second.Data) != `{"secret":"retained-only"}` || second.Content[0].Text != "visible first" {
					t.Fatalf("background content not independently owned: %v %v", second, err)
				}
			} else {
				if err = a.Start("go"); err != nil {
					t.Fatal(err)
				}
				if _, err = a.Wait(ctx); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case result := <-hooks:
				if string(result.Data) != `{"secret":"retained-only"}` || result.Content[1].Text != "visible second" {
					t.Fatal("hook lost result")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestBridgeUsesRegisteredExecutionPolicy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	original := contentTool{}
	scheduled, err := tool.WithExecution(original, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewSession(ctx, &Agent{Parameters: agentctx.AgentParameters{Model: deferredModel(func(context.Context, model.Request) (model.Response, error) { return deferredComplete(), nil })}, Tools: []tool.Tool{tooltest.Search()}, DeferredTools: []DeferredTool{{Tool: scheduled}}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	bridge, err := tool.NewRegistry([]tool.Tool{original})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.invokeBridgeTool(ctx, a.baselineDefinition(), "", bridge, deferredCall("nested", "content", `{"background":true}`))
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		ID string `json:"tool_run_id"`
	}
	if err = json.Unmarshal(result.Data, &receipt); err != nil || receipt.ID == "" {
		t.Fatalf("not a background admission: %s %v", result.Data, err)
	}
	handle, ok := a.Work(receipt.ID)
	if !ok {
		t.Fatal("background handle missing")
	}
	select {
	case <-handle.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestBackgroundCompletionRetainsPartialContentInHistoryAndTranscript(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", imageBytes.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	target, err := tool.WithExecution(contentTool{release: release, partial: true, image: im}, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	deliveredImages := 0
	m := deferredModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		for _, msg := range r.Messages().All() {
			if msg.BackgroundResults().Len() > 0 {
				n := 0
				for _, p := range msg.Content() {
					if !p.Image.Empty() {
						n++
					}
				}
				if n != 1 {
					t.Fatalf("completion delivered %d images", n)
				}
				deliveredImages = n
			}
		}
		if calls == 1 {
			return deferredBatch(deferredCall("launch", "content", `{}`)), nil
		}
		return deferredComplete(), nil
	})
	dir := t.TempDir()
	a, err := NewSession(ctx, &Agent{Parameters: agentctx.AgentParameters{Model: m, Images: true}, Tools: []tool.Tool{target}}, SessionConfig{TranscriptDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	assignment, err := a.StartRunForTest(UserMessage{Text: "run background"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = assignment.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err = a.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	validate := func(message model.Message) bool {
		if message.BackgroundResults().Len() == 0 {
			return false
		}
		result := message.BackgroundResults().At(0)
		if result.Data().String() != `{"secret":"retained-only"}` || len(result.Content()) != 3 || result.Content()[2].Image.Empty() || result.Content()[1].Text != "visible second" || !result.HasError() || result.Error().Message != "partial failure" {
			t.Fatalf("partial completion lost: %+v", result.Input())
		}
		if strings.Contains(message.Text(), "retained-only") || !strings.Contains(message.Text(), "visible first") {
			t.Fatalf("wrong background projection: %s", message.Text())
		}
		return true
	}
	if deliveredImages != 1 {
		t.Fatal("model did not receive completion image")
	}
	found := false
	for _, message := range a.History().All() {
		found = validate(message) || found
	}
	if !found {
		t.Fatal("no typed background completion in history")
	}
	if err = a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, a.ID(), a.ID()+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	persisted := false
	for scanner.Scan() {
		var record transcriptRecord
		if err = json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		if record.Message != nil {
			persisted = validate(record.Message.Message) || persisted
		}
	}
	if err = scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if !persisted {
		t.Fatal("typed background completion missing from durable transcript")
	}
}
