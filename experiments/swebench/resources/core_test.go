package main

import "testing"

func TestTimeWeightedMemory(t *testing.T) {
	samples := []sample{{Seconds: 0, Harness: counters{"rss": 10}}, {Seconds: 1, Harness: counters{"rss": 20}}, {Seconds: 4, Harness: counters{"rss": 40}}}
	if got := average(samples, "harness", "rss"); got == nil || *got != 26.25 {
		t.Fatalf("average=%v", got)
	}
	if got := peak(samples, "harness", "rss"); got == nil || *got != 40 {
		t.Fatalf("peak=%v", got)
	}
	delete(samples[1].Harness, "rss")
	if average(samples, "harness", "rss") != nil {
		t.Fatal("missing sample became zero")
	}
}
func TestCounterUnknownOrReset(t *testing.T) {
	for _, pair := range [][2]counters{{{"cpu": 2}, {"cpu": 1}}, {{}, {"cpu": 2}}, {{"cpu": 2}, {}}} {
		if delta(pair[0], pair[1], "cpu") != nil {
			t.Fatal("invalid delta")
		}
	}
	v := delta(counters{"cpu": 1}, counters{"cpu": 3}, "cpu")
	if v == nil || *v != 2 {
		t.Fatal(v)
	}
}
func TestProcessStat(t *testing.T) {
	p, e := parseProcess("42 (odd ) name) R 3 0 0 0 0 0 0 0 0 0 120 80 0 0 0 0 4 0 999 0 5", 100, 4096)
	if e != nil {
		t.Fatal(e)
	}
	if p.pid != 42 || p.parent != 3 || p.start != "999" || p.values["cpu_user_seconds"] != 1.2 || p.values["rss_bytes"] != 20480 {
		t.Fatalf("%+v", p)
	}
	if _, e = parseProcess("invalid", 100, 4096); e == nil {
		t.Fatal("accepted invalid")
	}
}

func TestIntermediateResetAndMissingCounters(t *testing.T) {
	for _, middle := range []counters{{"cpu": 1}, {}} {
		samples := []sample{{Harness: counters{"cpu": 2}}, {Harness: middle}, {Harness: counters{"cpu": 5}}}
		if seriesDelta(samples, "harness", "cpu") != nil {
			t.Fatal("invalid intermediate observation became valid")
		}
	}
}
