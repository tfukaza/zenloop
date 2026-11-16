package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func fieldsFile(path string) counters {
	out := counters{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, e := strconv.ParseFloat(f[1], 64)
		if e == nil {
			out[strings.TrimSuffix(f[0], ":")] = v
		}
	}
	return out
}
func proc(pid int, ticks float64) (process, error) {
	dir := fmt.Sprintf("/proc/%d", pid)
	data, e := os.ReadFile(dir + "/stat")
	if e != nil {
		return process{}, e
	}
	p, e := parseProcess(string(data), ticks, float64(os.Getpagesize()))
	if e != nil {
		return p, e
	}
	for k, v := range fieldsFile(dir + "/io") {
		p.values["io_"+k] = v
	}
	if entries, e := os.ReadDir(dir + "/fd"); e == nil {
		p.values["fds"] = float64(len(entries))
	}
	return p, nil
}
func containerCounters() counters {
	out := counters{}
	for _, name := range []string{"memory.current", "memory.peak", "memory.swap.current"} {
		if b, e := os.ReadFile("/sys/fs/cgroup/" + name); e == nil {
			if v, e := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); e == nil {
				out[strings.ReplaceAll(name, ".", "_")+"_bytes"] = v
			}
		}
	}
	for k, v := range fieldsFile("/sys/fs/cgroup/cpu.stat") {
		if strings.HasSuffix(k, "_usec") {
			out["cpu_"+strings.TrimSuffix(k, "_usec")+"_seconds"] = v / 1e6
		}
	}
	for k, v := range fieldsFile("/sys/fs/cgroup/memory.events") {
		out["memory_events_"+k] = v
	}
	if b, e := os.ReadFile("/sys/fs/cgroup/io.stat"); e == nil {
		out["io_read_bytes"] = 0
		out["io_write_bytes"] = 0
		for _, line := range strings.Split(string(b), "\n") {
			for _, f := range strings.Fields(line) {
				k, v, ok := strings.Cut(f, "=")
				if !ok {
					continue
				}
				n, e := strconv.ParseFloat(v, 64)
				if e != nil {
					continue
				}
				if k == "rbytes" {
					out["io_read_bytes"] += n
				}
				if k == "wbytes" {
					out["io_write_bytes"] += n
				}
			}
		}
	}
	if b, e := os.ReadFile("/proc/net/dev"); e == nil {
		out["network_rx_bytes"] = 0
		out["network_tx_bytes"] = 0
		for _, line := range strings.Split(string(b), "\n") {
			_, tail, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			f := strings.Fields(tail)
			if len(f) < 16 {
				continue
			}
			rx, e := strconv.ParseFloat(f[0], 64)
			if e != nil {
				continue
			}
			tx, e := strconv.ParseFloat(f[8], 64)
			if e != nil {
				continue
			}
			out["network_rx_bytes"] += rx
			out["network_tx_bytes"] += tx
		}
	}
	return out
}
func descendants(root int, ticks float64) int {
	entries, e := os.ReadDir("/proc")
	if e != nil {
		return 0
	}
	parents := map[int]int{}
	for _, entry := range entries {
		pid, e := strconv.Atoi(entry.Name())
		if e != nil {
			continue
		}
		p, e := proc(pid, ticks)
		if e == nil {
			parents[pid] = p.parent
		}
	}
	count := 0
	for pid := range parents {
		if pid == root {
			continue
		}
		seen := map[int]bool{}
		for current := pid; current > 0 && !seen[current]; current = parents[current] {
			if current == root {
				count++
				break
			}
			seen[current] = true
		}
	}
	return count
}
func capture(start time.Time, pid int, identity string, ticks float64) sample {
	s := sample{Seconds: time.Since(start).Seconds(), Harness: counters{}, Container: containerCounters(), Collector: counters{}}
	if p, e := proc(pid, ticks); e == nil && p.start == identity {
		s.Harness = p.values
	}
	if p, e := proc(os.Getpid(), ticks); e == nil {
		s.Collector = p.values
	}
	s.Descendants = descendants(pid, ticks)
	return s
}
func summarize(samples []sample, exit int, timedOut bool, elapsed float64) map[string]any {
	summary := map[string]any{"version": 1, "interval_ms": 100, "elapsed_seconds": elapsed, "exit_code": exit, "timed_out": timedOut, "sample_count": len(samples), "status": "unavailable"}
	for _, scope := range []string{"harness", "container", "collector"} {
		key := "rss_bytes"
		if scope == "container" {
			key = "memory_current_bytes"
		}
		stats := map[string]*float64{"average_memory_bytes": average(samples, scope, key), "sampled_peak_memory_bytes": peak(samples, scope, key), "peak_threads": peak(samples, scope, "threads"), "peak_fds": peak(samples, scope, "fds")}

		keys := []string{"cpu_user_seconds", "cpu_system_seconds", "io_rchar", "io_wchar", "io_read_bytes", "io_write_bytes", "io_cancelled_write_bytes"}
		if scope == "container" {
			keys = []string{"cpu_usage_seconds", "cpu_user_seconds", "cpu_system_seconds", "io_read_bytes", "io_write_bytes", "network_rx_bytes", "network_tx_bytes", "memory_events_oom", "memory_events_oom_kill"}
			stats["lifetime_peak_memory_bytes"] = peak(samples, scope, "memory_peak_bytes")
			stats["sampled_peak_swap_bytes"] = peak(samples, scope, "memory_swap_current_bytes")
		}

		for _, key := range keys {
			stats[key] = seriesDelta(samples, scope, key)
		}
		cpu := stats["cpu_usage_seconds"]
		if scope != "container" {
			u, s := stats["cpu_user_seconds"], stats["cpu_system_seconds"]
			if u != nil && s != nil {
				v := *u + *s
				cpu = &v
				stats["cpu_total_seconds"] = cpu
			}
		}
		stats["average_cpu_percent"] = nil
		if cpu != nil && elapsed > 0 {
			v := 100 * (*cpu) / elapsed
			stats["average_cpu_percent"] = &v
		}
		summary[scope] = stats
	}
	// Memory integration requires a live harness at each boundary; the final terminal sample carries the last live memory observation.
	h := summary["harness"].(map[string]*float64)
	c := summary["container"].(map[string]*float64)
	if h["average_memory_bytes"] != nil && h["cpu_total_seconds"] != nil && c["average_memory_bytes"] != nil && c["cpu_usage_seconds"] != nil {
		summary["status"] = "passed"
	}
	summary["notes"] = []string{"Harness CPU and memory peaks are sampled; very short processes or final CPU increments may be missed.", "Harness includes in-process tools. Container includes external tools and collector overhead.", "Process I/O includes waited-for children; character counters include pipes. Do not sum process counters.", "Container peak is sampled during execution; lifetime kernel peak also includes container setup.", "Network is container interface traffic, not per-process attribution. Counters unavailable or reset are null."}
	return summary
}
func writeJSON(path string, value any) error {
	b, e := json.MarshalIndent(value, "", "  ")
	if e != nil {
		return e
	}
	return os.WriteFile(path, append(b, '\n'), 0600)
}
func main() { os.Exit(run()) }
func run() int {
	output := flag.String("output", "/artifacts", "telemetry directory")
	timeout := flag.Duration("timeout", 10*time.Minute, "execution deadline")
	flag.Parse()
	if flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "collector requires a command")
		return 2
	}
	if e := os.MkdirAll(*output, 0700); e != nil {
		fmt.Fprintln(os.Stderr, e)
		return 2
	}
	ticksOut, e := exec.Command("getconf", "CLK_TCK").Output()
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		return 2
	}
	ticks, e := strconv.ParseFloat(strings.TrimSpace(string(ticksOut)), 64)
	if e != nil || ticks <= 0 {
		return 2
	}
	log, e := os.OpenFile(filepath.Join(*output, "resources.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		return 2
	}
	defer log.Close()
	encoder := json.NewEncoder(log)
	var telemetryError error
	emit := func(value sample) {
		if err := encoder.Encode(value); err != nil && telemetryError == nil {
			telemetryError = err
		}
	}
	cmd := exec.Command(flag.Arg(0), flag.Args()[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start := time.Now()
	baseline := sample{Container: containerCounters(), Collector: counters{}, Harness: counters{}}
	if e = cmd.Start(); e != nil {
		writeJSON(filepath.Join(*output, "resources.json"), map[string]any{"status": "unavailable", "error": e.Error()})
		fmt.Fprintln(os.Stderr, e)
		return 127
	}
	if err := os.WriteFile(filepath.Join(*output, "collector.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		telemetryError = err
	}
	p, e := proc(cmd.Process.Pid, ticks)
	identity := p.start
	first := capture(start, cmd.Process.Pid, identity, ticks)
	// Root CPU starts from zero at exec. Baseline container counters are captured before launch.
	baseline.Harness = counters{"cpu_user_seconds": 0, "cpu_system_seconds": 0}
	for k, v := range first.Harness {
		if strings.HasPrefix(k, "io_") {
			baseline.Harness[k] = 0
		} else if !strings.HasPrefix(k, "cpu_") {
			baseline.Harness[k] = v
		}
	}
	baseline.Collector = first.Collector
	samples := []sample{baseline}
	emit(baseline)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(*timeout)
	defer timer.Stop()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	timedOut := false
	var waitErr error
loop:
	for {
		select {
		case <-ticker.C:
			s := capture(start, cmd.Process.Pid, identity, ticks)
			samples = append(samples, s)
			emit(s)
		case waitErr = <-done:
			break loop
		case <-timer.C:
			timedOut = true
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			waitErr = <-done
			break loop
		case <-signals:
			syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case waitErr = <-done:
			case <-time.After(2 * time.Second):
				syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				waitErr = <-done
			}
			break loop
		}
	}
	// Stop any background children left in the workload process group.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	end := capture(start, cmd.Process.Pid, identity, ticks)
	// Bound memory integration to command exit, retaining the last observed live value across the final sample gap.
	if len(end.Harness) == 0 {
		end.Harness = samples[len(samples)-1].Harness
	}
	samples = append(samples, end)
	emit(end)
	code := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			code = ee.ExitCode()
			if code < 0 {
				code = 128 + int(ee.Sys().(syscall.WaitStatus).Signal())
			}
		} else {
			code = 1
		}
	}
	if timedOut {
		code = 124
	}
	summary := summarize(samples, code, timedOut, end.Seconds)
	summary["harness_pid"] = cmd.Process.Pid
	summary["harness_start_ticks"] = identity
	maxChildren := 0
	for _, sample := range samples {
		if sample.Descendants > maxChildren {
			maxChildren = sample.Descendants
		}
	}
	summary["sampled_peak_descendants"] = maxChildren
	maxGap := 0.0
	missed := 0
	for i := 1; i < len(samples); i++ {
		gap := samples[i].Seconds - samples[i-1].Seconds
		if gap > maxGap {
			maxGap = gap
		}
		if gap > 0.15 {
			missed += int(gap/0.1) - 1
		}
	}
	summary["max_sample_gap_seconds"] = maxGap
	summary["estimated_missed_ticks"] = missed

	if err := log.Sync(); err != nil && telemetryError == nil {
		telemetryError = err
	}
	if telemetryError != nil {
		summary["status"] = "unavailable"
		summary["telemetry_error"] = telemetryError.Error()
	}
	if e != nil {
		summary["status"] = "unavailable"
		summary["identity_error"] = e.Error()
	}
	if err := writeJSON(filepath.Join(*output, "resources.json"), summary); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return code
}
