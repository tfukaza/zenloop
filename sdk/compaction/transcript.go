package compaction

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

// transcript serializes one complete unit at a time in chronological order.
func transcript(window sdk.ContextWindow) (io.Reader, error) {
	cursor, err := window.UnitCursor()
	if err != nil {
		return nil, err
	}
	var units []sdk.ContextUnit
	for unit, ok := cursor.Prev(); ok; unit, ok = cursor.Prev() {
		switch unit.Messages().At(0).Kind {
		case sdk.RuntimeContextKind, sdk.RuntimeBaselineKind, sdk.RuntimeContinuationKind:
			continue
		default:
			units = append(units, unit)
		}
	}
	slices.Reverse(units)
	return &transcriptReader{units: units}, nil
}

type transcriptReader struct {
	units   []sdk.ContextUnit
	next    int
	current *bytes.Reader
}

func (r *transcriptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.current == nil || r.current.Len() == 0 {
		r.current = nil
		if r.next == len(r.units) {
			return 0, io.EOF
		}
		data, err := json.Marshal(transcriptMessages(r.units[r.next].Messages()))
		if err != nil {
			return 0, err
		}
		if r.next+1 < len(r.units) {
			data = append(data, '\n')
		}
		r.current = bytes.NewReader(data)
		r.next++
	}
	return r.current.Read(p)
}

// transcriptMessage quotes raw tool arguments/results so malformed arguments
// remain useful data after a recoverable tool validation error.
type transcriptMessage struct {
	Role        model.Role         `json:"role"`
	Reasoning   []string           `json:"reasoning,omitempty"`
	Text        string             `json:"text,omitempty"`
	ToolCalls   []transcriptCall   `json:"tool_calls,omitempty"`
	ToolResults []transcriptResult `json:"tool_results,omitempty"`
}
type transcriptCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type transcriptResult struct {
	CallID        string           `json:"call_id"`
	Name          string           `json:"name"`
	Data          string           `json:"data"`
	Error         *model.ToolError `json:"error"`
	Work          *work.Info       `json:"work,omitempty"`
	ProviderError *model.ToolError `json:"provider_error,omitempty"`
}

func transcriptMessages(entries model.List[sdk.ContextMessage]) []transcriptMessage {
	out := make([]transcriptMessage, entries.Len())
	for i, entry := range entries.All() {
		m := entry.Message
		out[i] = transcriptMessage{Role: m.Role(), Text: m.Text(), Reasoning: reasoningStrings(m.Reasoning())}
		for _, call := range m.ToolCalls().All() {
			out[i].ToolCalls = append(out[i].ToolCalls, transcriptCall{ID: call.ID(), Name: call.Name(), Arguments: call.Arguments().String()})
		}
		for _, result := range m.ToolResults().All() {
			data := result.Data()
			visible := data.String()
			if result.Content() != nil {
				visible = model.ContentText(result.Content())
			}
			entry := transcriptResult{CallID: result.CallID(), Name: result.Name(), Data: visible}
			if result.HasError() {
				failure := result.Error()
				entry.Error = &failure
			}
			if result.HasWork() {
				info := result.Work()
				entry.Work = &info
			}
			if data.Present() && !data.Valid() {
				entry.ProviderError = &model.ToolError{Message: "invalid tool result"}
			}
			out[i].ToolResults = append(out[i].ToolResults, entry)
		}
	}
	return out
}

func reasoningStrings(values model.List[string]) []string {
	if values.Len() == 0 {
		return nil
	}
	out := make([]string, values.Len())
	for i, value := range values.All() {
		out[i] = value
	}
	return out
}
