package builtin

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCapturePrefix(t *testing.T) {
	for _, test := range []struct {
		name      string
		writes    []string
		want      string
		truncated bool
	}{
		{name: "empty", writes: []string{"", ""}},
		{name: "exact bound", writes: []string{"ab", "cd", ""}, want: "abcd"},
		{name: "overflow", writes: []string{"ab", "cdef", "later"}, want: "abcd", truncated: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := &capture{limit: 4}
			for _, write := range test.writes {
				if n, err := output.Write([]byte(write)); n != len(write) || err != nil {
					t.Fatalf("Write(%q) = %d, %v; want %d, nil", write, n, err, len(write))
				}
			}
			if got := output.buf.String(); got != test.want || output.truncated != test.truncated {
				t.Fatalf("capture = %q, truncated=%v; want %q, %v", got, output.truncated, test.want, test.truncated)
			}
		})
	}
}

// BenchmarkShellCapture isolates bounded stdout/stderr capture and serialization
// from process startup and scheduling. Each iteration starts with empty buffers.
func BenchmarkShellCapture(b *testing.B) {
	for _, test := range []struct {
		name        string
		size, chunk int
	}{
		{"small", 16, 32 << 10},
		{"truncated32KiBChunks", DefaultMaxOutputBytes + 32<<10, 32 << 10},
		{"truncated1KiBChunks", DefaultMaxOutputBytes + 32<<10, 1 << 10},
	} {
		b.Run(test.name, func(b *testing.B) {
			payload := bytes.Repeat([]byte("x"), test.size)
			var result string
			b.ReportAllocs()
			for b.Loop() {
				stdout, stderr := &capture{limit: DefaultMaxOutputBytes}, &capture{limit: DefaultMaxOutputBytes}
				for offset := 0; offset < len(payload); offset += test.chunk {
					chunk := payload[offset:min(offset+test.chunk, len(payload))]
					_, _ = stdout.Write(chunk)
					_, _ = stderr.Write(chunk)
				}
				out := ShellOutput{Stdout: stdout.buf.String(), Stderr: stderr.buf.String(), StdoutTruncated: stdout.truncated, StderrTruncated: stderr.truncated}
				data, err := json.Marshal(out)
				if err != nil {
					b.Fatal(err)
				}
				result = string(data)
			}
			var got ShellOutput
			if err := json.Unmarshal([]byte(result), &got); err != nil {
				b.Fatal(err)
			}
			text := strings.Repeat("x", min(test.size, DefaultMaxOutputBytes))
			truncated := test.size > DefaultMaxOutputBytes
			want := ShellOutput{Stdout: text, Stderr: text, StdoutTruncated: truncated, StderrTruncated: truncated}
			if got != want {
				b.Fatal("serialized output differs from the retained prefixes and truncation flags")
			}
		})
	}
}
