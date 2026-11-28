//go:build unix

package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// rgSearchFixture is an experimental stdin-per-file backend for the benchmark's
// fixed needle pattern. Only validated, bounded file snapshots reach the child.
func rgSearchFixture(ctx context.Context, executable, dir, mode string, files *workspace.FS) (SearchOutput, time.Duration, error) {
	out := SearchOutput{Mode: mode}
	switch mode {
	case "content":
		out.Matches = []SearchMatch{}
	case "files":
		out.Paths = []string{}
	case "count":
		out.Counts = []SearchCount{}
	}
	var cpu time.Duration
	err := walkHostSearchAfter(ctx, files, dir, nil, false, func(name, relative string) error {
		file, err := files.OpenRead(name)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(file, workspace.DefaultMaxReadBytes+1))
		err = errors.Join(err, file.Close())
		if err != nil {
			return err
		}
		if len(data) > int(workspace.DefaultMaxReadBytes) {
			out.SkippedLarge++
			out.Truncated = true
			return nil
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			out.SkippedBinary++
			return nil
		}
		flags := []string{"--no-config", "--no-mmap", "--encoding", "none", "--text", "--threads", "1", "--fixed-strings"}
		switch mode {
		case "content":
			flags = append(flags, "--json")
		case "files":
			flags = append(flags, "--quiet")
		case "count":
			flags = append(flags, "--count")
		}
		flags = append(flags, "-e", "needle", "--", "-")
		cmd := exec.CommandContext(ctx, executable, flags...)
		cmd.Stdin = bytes.NewReader(data)
		stdout, stderr := &capture{limit: 8 << 20}, &capture{limit: 4096}
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		cmd.WaitDelay = 250 * time.Millisecond
		err = cmd.Run()
		if cmd.ProcessState != nil {
			cpu += cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
		}
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				return nil
			}
			return fmt.Errorf("rg: %w: %s", err, stderr.buf.String())
		}
		if stdout.truncated || stderr.truncated {
			return errors.New("rg fixture output exceeded cap")
		}
		switch mode {
		case "files":
			out.Paths = append(out.Paths, filepath.ToSlash(relative))
		case "count":
			count, err := strconv.Atoi(strings.TrimSpace(stdout.buf.String()))
			if err != nil {
				return err
			}
			out.Counts = append(out.Counts, SearchCount{Path: filepath.ToSlash(relative), Count: count})
		case "content":
			decoder := json.NewDecoder(&stdout.buf)
			for {
				var event struct {
					Type string `json:"type"`
					Data struct {
						Lines struct {
							Text string `json:"text"`
						} `json:"lines"`
						Line int `json:"line_number"`
					} `json:"data"`
				}
				if err := decoder.Decode(&event); err == io.EOF {
					break
				} else if err != nil {
					return err
				}
				if event.Type == "match" {
					text := event.Data.Lines.Text
					if strings.HasSuffix(text, "\n") {
						text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
					}
					out.Matches = append(out.Matches, SearchMatch{Path: filepath.ToSlash(relative), Line: event.Data.Line, Text: text})
				}
			}
		}
		return nil
	})
	return out, cpu, err
}

func BenchmarkSearchBackends(b *testing.B) {
	executable, rgErr := exec.LookPath("rg")
	for _, fixture := range []struct {
		name    string
		files   int
		content string
	}{{"tiny", 1, "ordinary\nneedle needle\n"}, {"source-tree", 64, strings.Repeat("ordinary source line\n", 48) + "needle\n"}, {"large-sparse", 4, strings.Repeat("ordinary source line\n", 12000) + "needle\n"}} {
		dir := b.TempDir()
		for i := range fixture.files {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.txt", i)), []byte(fixture.content), 0600); err != nil {
				b.Fatal(err)
			}
		}
		files, err := workspace.Open(dir)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { _ = files.Close() })
		for _, mode := range []string{"content", "files", "count"} {
			input, _ := json.Marshal(map[string]string{"pattern": "needle", "mode": mode})
			ctx := tool.Context{Context: b.Context(), Files: files}
			expected := SearchOutput{Mode: mode}
			switch mode {
			case "content":
				expected.Matches = []SearchMatch{}
			case "files":
				expected.Paths = []string{}
			case "count":
				expected.Counts = []SearchCount{}
			}
			line := strings.Count(fixture.content, "\n")
			for i := range fixture.files {
				name := fmt.Sprintf("%03d.txt", i)
				switch mode {
				case "content":
					expected.Matches = append(expected.Matches, SearchMatch{Path: name, Line: line, Text: strings.TrimSuffix(fixture.content[strings.LastIndex(strings.TrimSuffix(fixture.content, "\n"), "\n")+1:], "\n")})
				case "files":
					expected.Paths = append(expected.Paths, name)
				case "count":
					expected.Counts = append(expected.Counts, SearchCount{Path: name, Count: 1})
				}
			}
			for _, backend := range []string{"go", "rg"} {
				b.Run(fixture.name+"/"+mode+"/"+backend, func(b *testing.B) {
					if backend == "rg" && rgErr != nil {
						b.Skip("rg executable required for optional comparison")
					}
					run := func() (SearchOutput, time.Duration, error) {
						if backend == "rg" {
							out, cpu, err := rgSearchFixture(b.Context(), executable, dir, mode, files)
							if err != nil {
								return out, cpu, err
							}
							data, err := json.Marshal(out)
							if err == nil {
								err = json.Unmarshal(data, &out)
							}
							return out, cpu, err
						}
						data, err := (Search{}).Execute(ctx, input)
						var out SearchOutput
						if err == nil {
							err = json.Unmarshal(data.Data, &out)
						}
						return out, 0, err
					}
					got, _, err := run()
					if err != nil || !reflect.DeepEqual(got, expected) {
						b.Fatalf("fixture result: got%+v want%+v err%v", got, expected, err)
					}
					childCPU := time.Duration(0)
					b.ReportAllocs()
					var before, after syscall.Rusage
					_ = syscall.Getrusage(syscall.RUSAGE_SELF, &before)
					for b.Loop() {
						_, cpu, err := run()
						if err != nil {
							b.Fatal(err)
						}
						childCPU += cpu
					}
					_ = syscall.Getrusage(syscall.RUSAGE_SELF, &after)
					parentCPU := after.Utime.Nano() + after.Stime.Nano() - before.Utime.Nano() - before.Stime.Nano()
					b.ReportMetric(float64(parentCPU)/float64(b.N), "parent-cpu-ns/op")
					b.ReportMetric(float64(parentCPU+childCPU.Nanoseconds())/float64(b.N), "total-cpu-ns/op")
					b.ReportMetric(float64(childCPU.Nanoseconds())/float64(b.N), "child-cpu-ns/op")
				})
			}
		}
	}
}
