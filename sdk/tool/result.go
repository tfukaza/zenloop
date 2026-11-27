package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/model"
)

// TextResult is the conventional object returned by text-oriented tools.
type TextResult struct {
	Text string `json:"text"`
}

// Text encodes a text result as a JSON object.
func Text(value string) json.RawMessage { b, _ := json.Marshal(TextResult{value}); return b }

// TextSchema returns an independently owned schema for TextResult.
func TextSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}, "additionalProperties": false}
}

// Invoke validates a foreground invocation and its result. Arguments and results
// are independently owned; tools must not mutate result bytes after returning.
func (r *Registry) Invoke(ctx Context, call model.ToolCall) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	p, err := r.PrepareCall(call)
	if err != nil {
		return Result{}, err
	}
	if p.Background {
		return Result{}, fmt.Errorf("background execution is unavailable")
	}
	if p.Options.Timeout > 0 {
		c, cancel := contextWithTimeout(ctx, p.Options.Timeout)
		defer cancel()
		ctx = c
	}
	return p.Tool.Execute(ctx, slices.Clone(p.Arguments))
}

// resultTool owns one immutable registered binding and its validation schemas.
type resultTool struct {
	inner  Tool
	spec   Definition
	input  *jsonschema.Schema
	schema *jsonschema.Schema
}

func (t resultTool) Definition() Definition {
	return cloneDefinition(t.spec)
}
func (t resultTool) ExecutionOptions() ExecutionOptions { return Execution(t.inner) }
func (t resultTool) PrepareArguments(args json.RawMessage) (json.RawMessage, bool, error) {
	return PrepareArguments(t.inner, args)
}
func (t resultTool) RequiresForeground() bool {
	return requiresForeground(t.inner)
}
func (t resultTool) Execute(ctx Context, args json.RawMessage) (result Result, err error) {
	defer func() {
		if recover() != nil {
			result = Result{}
			err = fmt.Errorf("tool panic")
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	result, err = t.inner.Execute(ctx, args)
	for i, part := range result.Content {
		if !part.Image.Empty() && part.Text != "" {
			result.Content[i] = model.ContentPart{Text: "[Invalid tool content omitted]"}
			err = errors.Join(err, fmt.Errorf("tool %q returned a content part containing text and image", t.spec.Name))
		}
	}

	if len(result.Data) == 0 && err != nil {
		return result.Clone(), err
	}
	decoder := json.NewDecoder(bytes.NewReader(result.Data))
	decoder.UseNumber()
	var object map[string]any
	if decodeErr := decoder.Decode(&object); decodeErr != nil || object == nil {
		return Result{}, fmt.Errorf("tool %q returned invalid object data", t.spec.Name)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Result{}, fmt.Errorf("tool %q returned multiple JSON values", t.spec.Name)
	}
	if t.schema.Validate(object) != nil {
		return Result{}, fmt.Errorf("tool %q result does not match output schema", t.spec.Name)
	}
	return result.Clone(), err
}

func (t resultTool) ExecutionBase() Tool {
	if base, ok := t.inner.(interface{ ExecutionBase() Tool }); ok {
		return base.ExecutionBase()
	}
	return executionBaseTool{inner: t.inner, spec: t.spec}
}
