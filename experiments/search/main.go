//go:build darwin || linux

// Command search measures real Search tools through deterministic SDK sessions.
// Fixtures are supplied by the controller so their creation is outside client RSS.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
)

type scriptedModel struct {
	mode                string
	files, lines, calls int
}

func (m *scriptedModel) ModelID() string { return "deterministic-search" }
func (m *scriptedModel) Generate(_ context.Context, request model.Request) (model.Response, error) {
	m.calls++
	if m.calls == 1 {
		if request.Messages().Len() != 1 || request.Messages().At(0).Text() != "find needle" {
			return model.Response{}, fmt.Errorf("unexpected initial request")
		}
		args, _ := json.Marshal(map[string]string{"pattern": "needle", "mode": m.mode})
		return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "search-call", Name: "search", Arguments: args})}})}, nil
	}
	if m.calls != 2 || request.Messages().Len() != 3 {
		return model.Response{}, fmt.Errorf("unexpected model call %d", m.calls)
	}
	results := request.Messages().At(2).ToolResults()
	if results.Len() != 1 || results.At(0).HasError() {
		return model.Response{}, fmt.Errorf("missing successful search result")
	}
	var got filetools.SearchOutput
	if err := results.At(0).Data().Decode(&got); err != nil {
		return model.Response{}, err
	}
	want := filetools.SearchOutput{Mode: m.mode}
	switch m.mode {
	case "content":
		want.Matches = []filetools.SearchMatch{}
	case "files":
		want.Paths = []string{}
	case "count":
		want.Counts = []filetools.SearchCount{}
	default:
		return model.Response{}, fmt.Errorf("unknown mode")
	}
	for i := range m.files {
		name := fmt.Sprintf("%03d.txt", i)
		switch m.mode {
		case "content":
			want.Matches = append(want.Matches, filetools.SearchMatch{Path: name, Line: m.lines + 1, Text: "needle"})
		case "files":
			want.Paths = append(want.Paths, name)
		case "count":
			want.Counts = append(want.Counts, filetools.SearchCount{Path: name, Count: 1})
		}
	}
	if !reflect.DeepEqual(got, want) {
		return model.Response{}, fmt.Errorf("search output differs from fixture: %+v", got)
	}
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	dir := flag.String("dir", "", "existing fixture directory")
	agents := flag.Int("agents", 1, "concurrent sessions, 1 or 4")
	mode := flag.String("mode", "content", "content, files or count")
	files := flag.Int("files", 8, "number of NNN.txt fixture files")
	lines := flag.Int("lines", 12000, "ordinary lines preceding final needle line")
	flag.Parse()
	if *dir == "" || (*agents != 1 && *agents != 4) || *files < 1 || *files > 200 || *lines < 0 {
		return fmt.Errorf("invalid resource probe arguments")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	blocked := make(chan struct{}, *agents)
	release := make(chan struct{})
	sessions := make([]*sdk.Session, 0, *agents)
	models := make([]*scriptedModel, 0, *agents)
	defer func() {
		for _, s := range sessions {
			_ = s.Close(context.Background())
		}
	}()
	for range *agents {
		implementation := filetools.Search{}
		gated := mainTool1{Spec: implementation.Definition(), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
			select {
			case blocked <- struct{}{}:
			case <-c.Done():
				return nil, c.Err()
			}
			select {
			case <-release:
			case <-c.Done():
				return nil, c.Err()
			}
			value, err := implementation.Execute(c, args)
			return value.Data, err
		}}
		m := &scriptedModel{mode: *mode, files: *files, lines: *lines}
		s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{gated}}, sdk.SessionConfig{WorkingDir: *dir})
		if err != nil {
			return err
		}
		sessions = append(sessions, s)
		models = append(models, m)
	}
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	encoder := json.NewEncoder(os.Stdout)
	if err := encoder.Encode(map[string]any{"kind": "ready", "agents": *agents, "mode": *mode}); err != nil {
		return err
	}
	var command struct {
		Kind string `json:"kind"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&command); err != nil {
		return err
	}
	if command.Kind != "run" {
		return fmt.Errorf("expected run command")
	}
	for _, s := range sessions {
		err := s.Start("find needle")
		if err != nil {
			return err
		}
	}
	for range *agents {
		select {
		case <-blocked:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	close(release)
	for i, s := range sessions {
		result, err := s.Wait(ctx)
		if err != nil {
			return err
		}
		if result.Text != "done" || result.ModelCalls != 2 || result.ToolCalls != 1 || models[i].calls != 2 {
			return fmt.Errorf("unexpected task result: %+v", result)
		}
	}
	for _, s := range sessions {
		if err := s.Close(ctx); err != nil {
			return err
		}
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return err
	}
	high := uint64(usage.Maxrss)
	if runtime.GOOS == "linux" {
		high *= 1024
	}
	return encoder.Encode(map[string]any{"kind": "result", "agents": *agents, "mode": *mode, "valid": true, "model_calls": *agents * 2, "tool_calls": *agents, "logical_file_bytes": *agents * *files * (*lines*21 + 7), "heap_alloc": after.HeapAlloc, "total_alloc_delta": after.TotalAlloc - before.TotalAlloc, "high_water_rss_bytes": high, "cpu_seconds": strconv.FormatFloat(float64(usage.Utime.Nano()+usage.Stime.Nano())/1e9, 'f', 9, 64)})
}
