// Command sandbox demonstrates structured tool calls through Python in Docker.
// It uses a fake model and a local authenticated fixture, requiring no API keys.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/docker"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	image := flag.String("image", "zenloop-sandbox:test", "Prebuilt sandbox image")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const credential = "demo-host-only-credential"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/issues/101":
			_ = json.NewEncoder(w).Encode(issueResult{101, "Fix login", "open"})
		case "/issues/102":
			_ = json.NewEncoder(w).Encode(issueResult{102, "Update docs", "closed"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	lookup := exampleTool1{Fn: func(c tool.Context, input issueInput) (issueResult, error) {
		var result issueResult
		req, err := http.NewRequestWithContext(c.Context, http.MethodGet, fmt.Sprintf("%s/issues/%d", server.URL, input.ID), nil)
		if err != nil {
			return result, fmt.Errorf("cannot build issue request")
		}
		req.Header.Set("Authorization", "Bearer "+credential)
		response, err := server.Client().Do(req)
		if err != nil {
			return result, fmt.Errorf("issue service unavailable")
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return result, fmt.Errorf("issue lookup failed")
		}
		if json.NewDecoder(response.Body).Decode(&result) != nil {
			return result, fmt.Errorf("invalid issue response")
		}
		return result, nil
	}}

	backend, err := docker.New(docker.Config{DiscoverEndpoint: true, Image: *image})
	if err != nil {
		return err
	}
	executor, err := sandbox.New(sandbox.Config{Backend: backend, Tools: []tool.Tool{lookup}})
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "zenloop-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	enabled := []string{"execute_code"}
	session, err := codeyaml.NewSession(ctx, codeyaml.SessionConfig{
		WorkingDir: dir, Model: demoModel{}, Sandbox: executor,
		RootOverrides: agentrecipe.AgentConfigUpdate{
			Tools: &enabled,
			// The scripted demo model has no token-counting API.
			Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)},
		},
	})
	if err != nil {
		return err
	}
	defer session.Close(context.WithoutCancel(ctx))
	err = session.Start("Find open issues 101 and 102 using Python.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Print(result.Text)
	return nil
}

type demoModel struct{}

func (demoModel) ModelID() string { return "test" }

func (demoModel) Generate(_ context.Context, request model.Request) (model.Response, error) {
	messages := request.Messages()
	var last model.Message
	for i := messages.Len() - 1; i >= 0; i-- {
		if message := messages.At(i); message.Role() != model.Developer {
			last = message
			break
		}
	}
	if last.Role() == model.Tool {
		result := last.ToolResults().At(0)
		if result.HasError() {
			return model.Response{}, fmt.Errorf("%s", result.Error().Message)
		}
		var out shell.ShellOutput
		if err := result.Data().Decode(&out); err != nil {
			return model.Response{}, err
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: out.Stdout}), StopReason: model.Complete}, nil
	}
	source := `
import json
from concurrent.futures import ThreadPoolExecutor
from zenloop_tools import tools, ToolError
catalog={tool["name"]:tool for tool in tools.list()}
assert "state" in catalog["lookup_issue"]["output_schema"]["properties"]
with ThreadPoolExecutor(max_workers=2) as pool:
    issues=list(pool.map(lambda id:tools.call("lookup_issue",{"id":id}),[101,102]))
print(json.dumps([issue for issue in issues if issue["state"]=="open"]))
`
	args, _ := json.Marshal(map[string]string{"code": source})
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "demo-code", Name: "execute_code", Arguments: args})}}), StopReason: model.ToolCalls}, nil
}

const (
	exampleTool1Name        = "lookup_issue"
	exampleTool1Description = "Look up an issue by number."
)

type exampleTool1 struct {
	Fn func(c tool.Context, input issueInput) (issueResult, error)
}

type issueInput struct {
	ID int `json:"id" description:"Issue number"`
}

type issueResult struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	State string `json:"state" description:"Issue status"`
}

func (t exampleTool1) Run(ctx tool.Context, input issueInput) (issueResult, error) {
	return t.Fn(ctx, input)
}
