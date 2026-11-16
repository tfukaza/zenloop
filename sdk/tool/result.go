package tool

import (
	"bytes"
	"encoding/json"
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
func (r *Registry) Invoke(ctx Context, call model.ToolCall) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := r.PrepareCall(call)
	if err != nil {
		return nil, err
	}
	if p.Background {
		return nil, fmt.Errorf("background execution is unavailable")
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
func (t resultTool) Execute(ctx Context, args json.RawMessage) (data json.RawMessage, err error) {
	defer func() {
		if recover() != nil {
			data = nil
			err = fmt.Errorf("tool panic")
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err = t.inner.Execute(ctx, args)
	if len(data) == 0 && err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var object map[string]any
	if decodeErr := decoder.Decode(&object); decodeErr != nil || object == nil {
		return nil, fmt.Errorf("tool %q returned invalid object data", t.spec.Name)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("tool %q returned multiple JSON values", t.spec.Name)
	}
	if t.schema.Validate(object) != nil {
		return nil, fmt.Errorf("tool %q result does not match output schema", t.spec.Name)
	}
	return slices.Clone(data), err
}

func (t resultTool) ExecutionBase() Tool {
	if base, ok := t.inner.(interface{ ExecutionBase() Tool }); ok {
		return base.ExecutionBase()
	}
	return executionBaseTool{inner: t.inner, spec: t.spec}
}
