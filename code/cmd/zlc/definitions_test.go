package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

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
