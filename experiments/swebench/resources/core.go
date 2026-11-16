package main

import (
	"fmt"
	"strconv"
	"strings"
)

type counters map[string]float64

type sample struct {
	Seconds     float64  `json:"seconds"`
	Harness     counters `json:"harness"`
	Container   counters `json:"container"`
	Collector   counters `json:"collector"`
	Descendants int      `json:"descendants"`
}

type process struct {
	pid, parent int
	start       string
	values      counters
}

func parseProcess(text string, ticks, pageSize float64) (process, error) {
	end := strings.LastIndex(text, ")")
	if end < 0 {
		return process{}, fmt.Errorf("invalid process stat")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(text, "(", 2)[0]))
	if err != nil {
		return process{}, err
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 22 {
		return process{}, fmt.Errorf("short process stat")
	}
	nums := map[int]string{1: "parent", 11: "cpu_user_seconds", 12: "cpu_system_seconds", 17: "threads", 21: "rss_bytes"}
	result := process{pid: pid, start: fields[19], values: counters{}}
	for index, name := range nums {
		v, e := strconv.ParseFloat(fields[index], 64)
		if e != nil {
			return process{}, e
		}
		if name == "parent" {
			result.parent = int(v)
		} else {
			result.values[name] = v
		}
	}
	result.values["cpu_user_seconds"] /= ticks
	result.values["cpu_system_seconds"] /= ticks
	result.values["rss_bytes"] *= pageSize
	return result, nil
}

func delta(first, last counters, key string) *float64 {
	a, ok := first[key]
	b, found := last[key]
	if !ok || !found || b < a {
		return nil
	}
	v := b - a
	return &v
}

func average(samples []sample, scope, key string) *float64 {
	var sum, duration float64
	for i := 1; i < len(samples); i++ {
		a, b := scopeValues(samples[i-1], scope), scopeValues(samples[i], scope)
		av, ok := a[key]
		bv, found := b[key]
		if !ok || !found {
			return nil
		}
		dt := samples[i].Seconds - samples[i-1].Seconds
		if dt <= 0 {
			return nil
		}
		sum += (av + bv) * 0.5 * dt
		duration += dt
	}
	if duration == 0 {
		return nil
	}
	v := sum / duration
	return &v
}
func scopeValues(s sample, scope string) counters {
	switch scope {
	case "harness":
		return s.Harness
	case "container":
		return s.Container
	default:
		return s.Collector
	}
}
func peak(samples []sample, scope, key string) *float64 {
	var v float64
	found := false
	for _, s := range samples {
		x, ok := scopeValues(s, scope)[key]
		if ok && (!found || x > v) {
			v = x
			found = true
		}
	}
	if !found {
		return nil
	}
	return &v
}

// seriesDelta rejects missing observations and resets anywhere in the measured window.
func seriesDelta(samples []sample, scope, key string) *float64 {
	if len(samples) < 2 {
		return nil
	}
	for i := 1; i < len(samples); i++ {
		if delta(scopeValues(samples[i-1], scope), scopeValues(samples[i], scope), key) == nil {
			return nil
		}
	}
	return delta(scopeValues(samples[0], scope), scopeValues(samples[len(samples)-1], scope), key)
}
