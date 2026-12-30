package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestNamedAndFileAgentRunsUseSelectedDefinition(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\nsystem_prompt: default project root\n")
	writeHarnessFile(t, dir, "agents/reviewer.md", "---\nname: reviewer\ndescription: Review a change\nmodel: {client: fake, id: test}\n---\nReview guidance.")
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, request model.Request) (model.Response, error) {
			if !strings.Contains(request.SystemPrompt(), "Review guidance.") ||
				strings.Contains(request.SystemPrompt(), "default project root") ||
				!strings.Contains(request.Messages().At(0).Text(), `{"fixture":3}`) {
				t.Errorf("unexpected bound agent request: %s %v", request.SystemPrompt(), request.Messages())
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "reviewed"}), StopReason: model.Complete}, nil
		}), nil
	}})
	for _, selector := range [][]string{{"--agent", "reviewer"}, {"--file", ".zenloop/agents/reviewer.md", "--save"}} {
		args := append([]string{"run", "--cwd", dir, "--inputs", `{"fixture":3}`, "--json"}, selector...)
		var out, diagnostics bytes.Buffer
		if err := run(t.Context(), args, unreadablePromptInput{}, &out, &diagnostics); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Text      string `json:"text"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Text != "reviewed" ||
			(selector[0] == "--file" && result.SessionID == "") {
			t.Fatalf("unexpected result %s, %v", out.Bytes(), err)
		}
		if result.SessionID != "" {
			out.Reset()
			resume := []string{"resume", "--cwd", dir, "--session", result.SessionID, "-p", "follow up"}
			if err := run(t.Context(), resume, unreadablePromptInput{}, &out, &diagnostics); err != nil || out.String() != "reviewed\n" {
				t.Fatalf("could not resume named-file session: %s, %v", out.Bytes(), err)
			}
		}
	}
}

func TestTeamStartsDeclaredMembersAndReturnsLeadResult(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\n")
	writeHarnessFile(t, dir, "agents/reviewer.md", "---\nname: reviewer\ndescription: Specialist\nmodel: {client: fake, id: test}\n---\nSpecialist guidance.")
	writeHarnessFile(t, dir, "agents/lead.md", "---\nname: lead\ndescription: Lead\nmodel: {client: fake, id: test}\n---\nLead guidance.")
	writeHarnessFile(t, dir, "team/review.yaml", `
version: 1
kind: Team
name: review
lead: lead
roles:
  - name: lead
    agent: agent:lead
    instruction: Synthesize findings
  - name: first
    agent: agent:reviewer
    instruction: Check effectiveness
  - name: second
    agent: ../agents/reviewer.md
    instruction: Check correctness
`)
	var specialists atomic.Int32
	var fail atomic.Bool
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, req model.Request) (model.Response, error) {
			text := "specialist result"
			prompt := req.SystemPrompt()
			if strings.Contains(prompt, "Lead guidance") {
				if !strings.Contains(prompt, "Synthesize findings") || specialists.Load() != 2 {
					t.Errorf("lead ran without the required assignments: %v", specialists.Load())
				}
				text = "team result"
			} else if strings.Contains(prompt, "Specialist guidance") {
				specialists.Add(1)
				input := req.Messages().At(0).Text()
				if fail.Load() && strings.Contains(input, "Check effectiveness") {
					return model.Response{}, errors.New("required check failed")
				}
				if !strings.Contains(input, "review patch") ||
					(!strings.Contains(input, "Check effectiveness") && !strings.Contains(input, "Check correctness")) {
					t.Errorf("unexpected member assignment: %s", input)
				}
			} else {
				t.Errorf("unexpected role: %s", prompt)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text}), StopReason: model.Complete}, nil
		}), nil
	}})
	var out, diagnostics bytes.Buffer
	args := []string{"run", "--cwd", dir, "--team", "review", "-p", "review patch"}
	if err := run(t.Context(), args, unreadablePromptInput{}, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if specialists.Load() != 2 || out.String() != "team result\n" {
		t.Fatalf("unexpected team result %q, members %d", out.String(), specialists.Load())
	}
	specialists.Store(0)
	fail.Store(true)
	out.Reset()
	if err := run(t.Context(), append(args, "--json"), unreadablePromptInput{}, &out, &diagnostics); err == nil || !strings.Contains(err.Error(), "required check failed") {
		t.Fatalf("required role failure was hidden: %v", err)
	}
	var failed struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &failed); err != nil || !strings.Contains(failed.Error, "required check failed") {
		t.Fatalf("missing required role error in %s: %v", out.Bytes(), err)
	}
}

func TestWorkflowRunsReviewersInParallelAndRetainsImplementer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\ntools: []\n")
	for _, name := range []string{"implementer", "reviewer"} {
		schema := ""
		if name == "reviewer" {
			schema = "output_schema: {type: object, properties: {verdict: {type: string}}, required: [verdict], additionalProperties: false}\n"
		}
		writeHarnessFile(t, dir, "agents/"+name+".md", fmt.Sprintf("---\nname: %s\ndescription: %s\n%s---\n%s guidance", name, name, schema, name))
	}
	writeHarnessFile(t, dir, "workflows/review.yaml", `
version: 1
kind: Workflow
name: review
inputs: {assignment: null}
steps:
  - name: rounds
    repeat:
      limit: 2
      steps:
        - name: implement
          invoke:
            definition: agent:implementer
            reuse: implementer
            instruction: implement
            inputs: {task: inputs.assignment, feedback: previous.reviews.steps.first.output.verdict}
        - name: reviews
          parallel:
            - name: first
              invoke: {definition: "agent:reviewer", instruction: first, inputs: {patch: steps.implement.text}}
            - name: second
              invoke: {definition: "agent:reviewer", instruction: second, inputs: {patch: steps.implement.text}}
            - name: third
              invoke: {definition: "agent:reviewer", instruction: third, inputs: {patch: steps.implement.text}}
      until:
        all:
          - {value: steps.reviews.steps.first.output.verdict, equals: first-approved}
          - {value: steps.reviews.steps.second.output.verdict, equals: second-approved}
          - {value: steps.reviews.steps.third.output.verdict, equals: third-approved}
output: {patch: steps.rounds.steps.implement.text}
`)
	type review struct{ round, name string }
	enter := make(chan review, 6)
	release := []chan struct{}{make(chan struct{}), make(chan struct{})}
	var calls int
	var mu sync.Mutex
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(ctx context.Context, req model.Request) (model.Response, error) {
			reply := func(text string) (model.Response, error) {
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text}), StopReason: model.Complete}, nil
			}
			var input string
			var conversationMessages int
			for _, message := range req.Input().Messages {
				switch message.Role() {
				case model.User:
					input = message.Text()
					conversationMessages++
				case model.Assistant:
					conversationMessages++
				}
			}
			if strings.Contains(req.SystemPrompt(), "implementer guidance") {
				mu.Lock()
				calls++
				call := calls
				mu.Unlock()
				if !strings.Contains(input, "fix issue") || (call == 2 && (!strings.Contains(input, "first-changes") || conversationMessages < 3)) {
					t.Errorf("round %d received %s from %d conversation messages", call, input, conversationMessages)
				}
				return reply(fmt.Sprintf("patch-%d", call))
			}
			name, _, _ := strings.Cut(input, "\n")
			if conversationMessages != 1 {
				t.Errorf("reviewer reused: %d conversation messages", conversationMessages)
			}
			round := "1"
			if strings.Contains(input, "patch-2") {
				round = "2"
			}
			enter <- review{round, name}
			index := 0
			verdict := "changes"
			if round == "2" {
				index, verdict = 1, "approved"
			}
			select {
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			case <-release[index]:
				return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{
					model.NewToolCall(model.ToolCallInput{ID: "verdict", Name: "submit_result", Arguments: json.RawMessage(fmt.Sprintf(`{"verdict":%q}`, name+"-"+verdict))}),
				}})}, nil
			}
		}), nil
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var out, diag bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"run", "--cwd", dir, "--workflow", "review", "-p", "fix issue", "--save", "--json"}, unreadablePromptInput{}, &out, &diag)
	}()
	for i, round := range []string{"1", "2"} {
		seen := map[string]bool{}
		for range 3 {
			select {
			case item := <-enter:
				if item.round != round || seen[item.name] {
					t.Fatalf("unexpected reviewer %+v in round %s", item, round)
				}
				seen[item.name] = true
			case err := <-done:
				t.Fatalf("run exited before parallel join: %v (%s)", err, out.String())
			case <-ctx.Done():
				t.Fatal("reviewers did not reach their gates")
			}
		}
		close(release[i])
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", out.String(), err)
		}
	case <-ctx.Done():
		t.Fatal("workflow did not settle after all reviewers released")
	}
	var result api.Run
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Status != api.RunSucceeded || string(result.Output) != `{"patch":"patch-2"}` {
		t.Fatalf("unexpected result %s: %v", out.String(), err)
	}
	reviewers := map[string]bool{}
	var implementer string
	for _, step := range result.Steps {
		if len(step.TaskIDs) == 0 {
			continue
		}
		id := step.AgentIDs[0]
		if strings.HasSuffix(step.Path, "/implement") {
			if implementer != "" && implementer != id {
				t.Fatal("implementer conversation was replaced")
			}
			implementer = id
		} else {
			if reviewers[id] {
				t.Fatalf("reviewer %s was reused", id)
			}
			reviewers[id] = true
		}
	}
	if len(reviewers) != 6 || implementer == "" {
		t.Fatalf("missing participant records: %+v", result.Steps)
	}
	out.Reset()
	if err := run(ctx, []string{"runs", "inspect", "--cwd", dir, result.ID}, unreadablePromptInput{}, &out, &diag); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), implementer) || !strings.Contains(out.String(), `"status":"succeeded"`) {
		t.Fatalf("offline projection lost run state: %s", out.String())
	}
}

func TestWorkflowComposesTeamAndStopsAtRepeatLimit(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\ntools: []\n")
	for _, name := range []string{"lead", "member"} {
		writeHarnessFile(t, dir, "agents/"+name+".md", fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n%s guidance", name, name, name))
	}
	writeHarnessFile(t, dir, "team/check.yaml", `
version: 1
kind: Team
name: check
lead: leader
roles:
  - {name: leader, agent: "agent:lead", instruction: summarize}
  - {name: checker, agent: "agent:member", instruction: examine}
`)
	writeHarnessFile(t, dir, "workflows/inner.yaml", `
version: 1
kind: Workflow
name: inner
inputs: {task: null}
steps:
  - name: check
    invoke: {definition: "team:check", inputs: {task: inputs.task}}
output: {verdict: steps.check.text}
`)
	writeHarnessFile(t, dir, "workflows/outer.yaml", `
version: 1
kind: Workflow
name: outer
inputs: {assignment: null}
steps:
  - name: attempts
    repeat:
      limit: 2
      steps:
        - name: attempt
          sequence:
            - name: check
              invoke: {definition: "workflow:inner", inputs: {task: inputs.assignment}}
      until: {value: steps.attempt.steps.check.output.verdict, equals: approved}
  - name: unreachable
    invoke: {definition: "agent:lead", instruction: unreachable}
output: {verdict: steps.attempts.steps.attempt.steps.check.output.verdict}
`)
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, req model.Request) (model.Response, error) {
			prompted := false
			for index := range req.Messages().Len() {
				if strings.Contains(req.Messages().At(index).Text(), "fix the issue") {
					prompted = true
				}
			}
			if !prompted {
				return model.Response{}, fmt.Errorf("missing task")
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "changes"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var output, diagnostics bytes.Buffer
	err := run(t.Context(), []string{"run", "--cwd", dir, "--file", ".zenloop/workflows/outer.yaml", "-p", "fix the issue", "--json"}, unreadablePromptInput{}, &output, &diagnostics)
	var exit runExit
	if !errors.As(err, &exit) || exit.code != 2 {
		t.Fatalf("want exhaustion exit 2, got %v (%s)", err, output.String())
	}
	var result api.Run
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.Status != api.RunUnsuccessful {
		t.Fatalf("unexpected result %s: %v", output.String(), err)
	}
	var teams int
	for _, step := range result.Steps {
		if step.Path == "/unreachable" {
			t.Fatal("started a step after repeat exhaustion")
		}
		if len(step.AgentIDs) == 2 && len(step.TaskIDs) == 2 && strings.Contains(string(step.Result), "changes") {
			teams++
		}
	}
	if teams != 2 {
		t.Fatalf("expected two fully recorded teams: %+v", result.Steps)
	}
}

func TestWorkflowRejectsOutOfScopeBindingBeforeWork(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\n")
	writeHarnessFile(t, dir, "agents/reviewer.md", "---\nname: reviewer\ndescription: Review\n---\nReview.")
	writeHarnessFile(t, dir, "workflows/review.yaml", `
version: 1
kind: Workflow
name: review
steps:
  - name: reviews
    parallel:
      - name: first
        invoke: {definition: "agent:reviewer", instruction: first}
      - name: second
        invoke: {definition: "agent:reviewer", inputs: {result: steps.first.text}}
`)
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		t.Error("compiled an invalid workflow into an executable session")
		return nil, fmt.Errorf("unexpected model binding")
	}})
	var out, diagnostics bytes.Buffer
	err := run(t.Context(), []string{"run", "--cwd", dir, "--workflow", "review", "--json"}, unreadablePromptInput{}, &out, &diagnostics)
	if err == nil || !strings.Contains(err.Error(), `binding "steps.first.text" is outside its scope`) || out.Len() != 0 {
		t.Fatalf("invalid parallel binding started work: %v, %s", err, out.String())
	}
}

func TestWorkflowFailureCancelsActiveSiblingAndRetainsResults(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\ntools: []\n")
	writeHarnessFile(t, dir, "agents/worker.md", "---\nname: worker\ndescription: Worker\n---\nWork.")
	writeHarnessFile(t, dir, "workflows/fail.yaml", `
version: 1
kind: Workflow
name: fail
steps:
  - name: parallel
    parallel:
      - name: sequence
        sequence:
          - name: completed
            invoke: {definition: "agent:worker", instruction: complete}
          - name: active
            invoke: {definition: "agent:worker", instruction: wait}
      - name: failing
        invoke: {definition: "agent:worker", instruction: fail}
  - name: unreachable
    invoke: {definition: "agent:worker", instruction: unreachable}
`)
	active := make(chan struct{})
	canceled := make(chan struct{})
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(ctx context.Context, req model.Request) (model.Response, error) {
			switch req.Messages().At(0).Text() {
			case "complete":
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "keep this"}), StopReason: model.Complete}, nil
			case "wait":
				close(active)
				<-ctx.Done()
				close(canceled)
				return model.Response{}, ctx.Err()
			case "fail":
				select {
				case <-ctx.Done():
					return model.Response{}, ctx.Err()
				case <-active:
					return model.Response{}, errors.New("blocked by failure")
				}
			default:
				t.Error("workflow started a step after the failed join")
				return model.Response{}, errors.New("unexpected invocation")
			}
		}), nil
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var output, diagnostics bytes.Buffer
	err := run(ctx, []string{"run", "--cwd", dir, "--workflow", "fail", "--json"}, unreadablePromptInput{}, &output, &diagnostics)
	if err == nil || !strings.Contains(err.Error(), "blocked by failure") {
		t.Fatalf("unexpected failure: %v", err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("run settled while the sibling was still active")
	}
	var result api.Run
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.Status != api.RunFailed ||
		!strings.Contains(output.String(), "keep this") {
		t.Fatalf("failure lost completed work: %s: %v", output.String(), err)
	}
}
