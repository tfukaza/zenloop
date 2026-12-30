package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
)

func runQualification() error {
	ctx := context.Background()
	experiment := pair{Workload: "dependent", Cadence: "warm", Repeat: 1, First: continuous}
	result := pairResult{Pair: experiment, Arms: make(map[string][]taskResult)}
	fixture := newFixture(experiment.Workload, experiment.Repeat)
	var runErr error
	for _, policy := range []string{continuous, compact} {
		rows, _, err := qualifyArm(ctx, fixture, policy)
		result.Arms[policy] = rows
		if err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("%s qualification: %w", policy, err))
		}
	}
	return errors.Join(runErr, json.NewEncoder(os.Stdout).Encode(buildReport([]pairResult{result})))
}

func qualifyArm(ctx context.Context, fixture fixture, policy string) (rows []taskResult, spent float64, err error) {
	const namespace = "offline-prefix"
	script := &qualificationScript{fixture: fixture, policy: policy, namespace: namespace}
	server := httptest.NewServer(script)
	defer server.Close()
	dir, err := os.MkdirTemp("", "compaction-qualification-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(dir)
	meter := newMeter(10, io.Discard)
	run, err := newTrial(ctx, server.URL, meter, fixture, policy, namespace, dir)
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		err = errors.Join(err, run.close(context.WithoutCancel(ctx)))
	}()
	for turn := 1; turn <= taskCount; turn++ {
		row, err := run.task(ctx, turn)
		rows = append(rows, row)
		if err != nil {
			return rows, meter.spent, errors.Join(err, script.failure())
		}
		if !row.Passed {
			return rows, meter.spent, fmt.Errorf("ticket %d failed grading: %s", turn, row.Error)
		}
	}
	return rows, meter.spent, script.verify()
}

type qualificationScript struct {
	mu                     sync.Mutex
	fixture                fixture
	policy, namespace      string
	ticket, step, requests int
	summaries              int
	err                    error
}

func (s *qualificationScript) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *qualificationScript) verify() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	wantSummaries := 0
	if s.policy == compact {
		wantSummaries = taskCount - 1
	}
	if s.err != nil {
		return s.err
	}
	if s.ticket != taskCount || s.step != 0 || s.summaries != wantSummaries || s.requests != taskCount*3+wantSummaries {
		return fmt.Errorf("script stopped at ticket %d step %d after %d primary/summary requests and %d summaries", s.ticket+1, s.step, s.requests, s.summaries)
	}
	return nil
}

func (s *qualificationScript) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reject := func(reason string) {
		s.err = fmt.Errorf("script ticket %d step %d: %s", s.ticket+1, s.step, reason)
		http.Error(w, s.err.Error(), http.StatusBadRequest)
	}

	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
		reject("unexpected method or credential in loopback request")
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		reject("cannot read request")
		return
	}
	body := string(data)
	hasOldRelease := strings.Contains(body, s.fixture.Tickets[0].ReleaseMarker)
	summary := strings.Contains(body, "Create a structured conversation checkpoint")
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/messages/count_tokens" {
		count := 1000
		// The retained history exceeds the test window. The replacement fits.
		if s.ticket > 0 && s.ticket < taskCount && s.step == 0 && !summary && strings.Contains(body, s.fixture.Tickets[s.ticket-1].ReleaseMarker) {
			count = 6000
		}
		fmt.Fprintf(w, `{"input_tokens":%d}`, count)
		return
	}
	if r.URL.Path != "/v1/messages" || s.ticket >= taskCount || !strings.Contains(body, `"ttl":"5m"`) ||
		!strings.Contains(body, `"thinking":{"type":"between_tools"}`) || !strings.Contains(body, s.namespace) {
		reject("unexpected generation request")
		return
	}

	s.requests++
	current := s.fixture.Tickets[s.ticket]
	var content any
	stop := "end_turn"
	usage := `{"input_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":600,"output_tokens":11}`
	switch {
	case summary:
		if s.policy != compact || s.step != 0 || s.ticket == 0 || s.summaries != s.ticket-1 || !strings.Contains(body, current.PromptMarker) {
			reject("unexpected summary")
			return
		}
		if strings.Contains(body, `"tools":`) {
			reject("summary received executable tools")
			return
		}
		s.summaries++
		content = map[string]any{"type": "text", "text": fmt.Sprintf("rolling checkpoint %d", s.ticket)}
		usage = `{"input_tokens":2500,"cache_read_input_tokens":0,"cache_creation_input_tokens":500,"output_tokens":37}`
	case s.step == 0:
		if !strings.Contains(body, current.PromptMarker) {
			reject("latest task missing from primary request")
			return
		}
		if s.ticket > 0 {
			if s.policy == compact && (hasOldRelease || strings.Count(body, "[Conversation checkpoint]") != 1 || !strings.Contains(body, fmt.Sprintf("rolling checkpoint %d", s.ticket))) {
				reject("treatment did not replace the old history with one checkpoint")
				return
			}
			if s.policy == continuous && (!hasOldRelease || strings.Contains(body, "[Conversation checkpoint]")) {
				reject("control lost its prior tool output")
				return
			}
		}
		content = scriptedTool(s.requests, "read_fixture", map[string]string{"path": current.Release})
		stop, s.step = "tool_use", 1
	case s.step == 1:
		if !strings.Contains(body, current.ReleaseMarker) {
			reject("read tool output missing")
			return
		}
		usage = `{"input_tokens":200,"cache_read_input_tokens":600,"cache_creation_input_tokens":4000,"output_tokens":11}`
		content = scriptedTool(s.requests, "write_module", map[string]string{"path": current.Module, "content": moduleSource(current.Module, current.Expected)})
		stop, s.step = "tool_use", 2
	case s.step == 2:
		if !strings.Contains(body, `"type":"tool_result"`) {
			reject("write result missing")
			return
		}
		usage = `{"input_tokens":100,"cache_read_input_tokens":4600,"cache_creation_input_tokens":300,"output_tokens":11}`
		content = map[string]any{"type": "text", "text": "Updated."}
		s.ticket, s.step = s.ticket+1, 0
	}
	writeScriptedMessage(w, content, stop, usage)
}

func scriptedTool(i int, name string, input any) map[string]any {
	return map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", i), "name": name, "input": input}
}

func writeScriptedMessage(w http.ResponseWriter, content any, stop, usage string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg_test", "model": modelID, "stop_reason": stop, "content": []any{content}, "usage": json.RawMessage(usage)})
}
