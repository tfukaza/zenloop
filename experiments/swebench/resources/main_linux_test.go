package main

import (
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCollectorHelper(t *testing.T) {
	raw := os.Getenv("ZENLOOP_COLLECTOR_TEST_ARGS")
	if raw == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		os.Exit(2)
	}
	os.Args = append([]string{"collector"}, args...)
	flag.CommandLine = flag.NewFlagSet("collector", flag.ExitOnError)
	os.Exit(run())
}

func TestWrapperPersistsExitAndTimeout(t *testing.T) {
	for _, test := range []struct {
		name, script, timeout string
		code                  int
		timedOut              bool
	}{
		{"nonzero", "sleep 0.2; exit 7", "2s", 7, false},
		{"timeout", "sleep 10", "200ms", 124, true},
		{"early", "exit 0", "2s", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			args, _ := json.Marshal([]string{"--output", dir, "--timeout", test.timeout, "--", "/bin/sh", "-c", test.script})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCollectorHelper$")
			cmd.Env = append(os.Environ(), "ZENLOOP_COLLECTOR_TEST_ARGS="+string(args))
			err := cmd.Run()
			code := 0
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					code = exit.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if code != test.code {
				t.Fatalf("exit %d, want %d", code, test.code)
			}
			data, err := os.ReadFile(filepath.Join(dir, "resources.json"))
			if err != nil {
				t.Fatal(err)
			}
			var summary map[string]any
			if err = json.Unmarshal(data, &summary); err != nil {
				t.Fatal(err)
			}
			if summary["timed_out"] != test.timedOut || summary["exit_code"] != float64(test.code) {
				t.Fatalf("summary %s", data)
			}
			if _, err = os.Stat(filepath.Join(dir, "resources.jsonl")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSummaryDoesNotFabricateMissingOrResetCounters(t *testing.T) {
	samples := []sample{
		{Seconds: 0, Harness: counters{"rss_bytes": 10, "cpu_user_seconds": 0, "cpu_system_seconds": 0}, Container: counters{"memory_current_bytes": 100, "cpu_usage_seconds": 2, "io_read_bytes": 10}, Collector: counters{}},
		{Seconds: 2, Harness: counters{"rss_bytes": 30, "cpu_user_seconds": 1, "cpu_system_seconds": 0.5}, Container: counters{"memory_current_bytes": 200, "cpu_usage_seconds": 4, "io_read_bytes": 5}, Collector: counters{}},
	}
	summary := summarize(samples, 0, false, 2)
	if summary["status"] != "passed" {
		t.Fatal(summary)
	}
	root := summary["harness"].(map[string]*float64)
	container := summary["container"].(map[string]*float64)
	if *root["average_memory_bytes"] != 20 || *root["cpu_total_seconds"] != 1.5 || *root["average_cpu_percent"] != 75 {
		t.Fatal(root)
	}
	if container["io_read_bytes"] != nil || container["network_rx_bytes"] != nil {
		t.Fatal("reset/missing counters became known", container)
	}
	delete(samples[0].Harness, "rss_bytes")
	if summarize(samples, 0, false, 2)["status"] != "unavailable" {
		t.Fatal("missing essential sample passed")
	}
}
