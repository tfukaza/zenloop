// Command workload demonstrates a Code agent using a credential gateway.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func repositoryTool(endpoint, expected, token string, client *http.Client) (tool.Tool, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || !strings.HasSuffix(u.Path, "/repos/"+expected) {
		return nil, errors.New("GitHub endpoint must be a fixed HTTPS repository URL")
	}
	parts := strings.Split(expected, "/")
	if !repositoryName.MatchString(expected) || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." || strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("valid repository and authentication token required")
	}
	owned := *client
	owned.Timeout = 10 * time.Second
	owned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return exampleTool1{Fn: func(ctx tool.Context, _ struct{}) (repositoryMetadata, error) {
		var result repositoryMetadata
		req, err := http.NewRequestWithContext(ctx.Context, http.MethodGet, endpoint, nil)
		if err != nil {
			return result, errors.New("cannot create GitHub request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		resp, err := owned.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			return result, errors.New("GitHub request failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return result, fmt.Errorf("GitHub service returned HTTP %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		if err != nil || len(body) > 1<<20 {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			return result, errors.New("GitHub response could not be read within limit")
		}
		if json.Unmarshal(body, &result) != nil || result.FullName != expected || result.DefaultBranch == "" || !result.Private {
			return repositoryMetadata{}, errors.New("GitHub service returned invalid repository metadata")
		}
		return result, nil
	}}, nil
}

func run(ctx context.Context, mode, cwd, transcripts string, input io.Reader, output io.Writer) error {
	config, err := codeyaml.LoadSession(ctx, codeyaml.SessionConfig{WorkingDir: cwd, TranscriptDir: transcripts})
	if err != nil {
		return err
	}
	if mode == "count" {
		counter, ok := config.Root.Parameters.Model.(model.InputTokenCounter)
		if !ok {
			return errors.New("configured model does not support native counting")
		}
		count, err := counter.CountInputTokens(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "Count this deployment smoke request."})}}))
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(count)
	}
	if mode != "report" {
		return errors.New("mode must be report or count")
	}
	github, err := repositoryTool(os.Getenv("ZENLOOP_GITHUB_URL"), os.Getenv("ZENLOOP_GITHUB_REPOSITORY"), os.Getenv("ZENLOOP_GITHUB_TOKEN"), http.DefaultClient)
	if err != nil {
		return err
	}
	config.Root.Tools = append(config.Root.Tools, github)
	prompt, err := io.ReadAll(io.LimitReader(input, (1<<20)+1))
	if err != nil || len(prompt) > 1<<20 || strings.TrimSpace(string(prompt)) == "" {
		return errors.New("a prompt of at most 1 MiB is required on stdin")
	}
	session, err := sdk.NewSession(ctx, config.Root, config.Config)
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start(string(prompt))
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

func main() {
	mode := flag.String("mode", "report", "report or count")
	cwd := flag.String("cwd", "/workspace", "Code working directory")
	transcripts := flag.String("transcript-dir", "/artifacts", "transcript directory")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 180*time.Second)
	defer timeout()
	if err := run(ctx, *mode, *cwd, *transcripts, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const (
	exampleTool1Name        = "github_repository"
	exampleTool1Description = "Read metadata for the deployment's configured GitHub repository."
)

type exampleTool1 struct {
	Fn func(ctx tool.Context, _ struct{}) (repositoryMetadata, error)
}

type repositoryMetadata struct {
	FullName      string  `json:"full_name"`
	Description   *string `json:"description"`
	Private       bool    `json:"private"`
	DefaultBranch string  `json:"default_branch"`
}

func (t exampleTool1) Run(ctx tool.Context, input struct{}) (repositoryMetadata, error) {
	return t.Fn(ctx, input)
}
