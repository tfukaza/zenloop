package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCLIInteractiveBannerRequiresTerminal(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"banner", "--interactive"}, strings.NewReader("q"), &out, io.Discard); err == nil || out.Len() != 0 {
		t.Fatalf("accepted redirected terminal: %v, %q", err, out.String())
	}
	if err := run(context.Background(), []string{"banner", "--help"}, nil, &out, io.Discard); err != nil || !strings.Contains(out.String(), "--interactive") {
		t.Fatalf("help missing interactive option: %v, %q", err, out.String())
	}
}

func TestCLIBanner(t *testing.T) {
	useFactories(t, nil)
	var out, diagnostics bytes.Buffer
	if err := run(context.Background(), []string{"banner"}, nil, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	plain := out.String()
	rows := strings.Split(strings.TrimSuffix(plain, "\n"), "\n")
	if len(rows) != 19 || !strings.HasSuffix(plain, "\n") {
		t.Fatalf("expected 19 newline-terminated rows, got %d", len(rows))
	}
	for _, row := range rows {
		if utf8.RuneCountInString(row) != 80 {
			t.Fatalf("row width = %d, want 80", utf8.RuneCountInString(row))
		}
		for _, char := range row {
			if !strings.ContainsRune(" ░▒▓█ZENLOOP.,:`'", char) {
				t.Fatalf("unexpected glyph or control character: %q", char)
			}
		}
	}
	const title = "Z   E   N   L   O   O   P"
	if strings.Count(plain, title) != 1 || string([]rune(rows[9])[27:52]) != title {
		t.Fatalf("wordmark is not centered: %q", rows[9])
	}
	if diagnostics.Len() != 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostics)
	}
	for _, args := range [][]string{{"banner", "extra"}, {"banner", "--color"}} {
		var rejected bytes.Buffer
		if err := run(context.Background(), args, nil, &rejected, io.Discard); err == nil || rejected.Len() != 0 {
			t.Fatalf("accepted arguments or wrote output: %v, %v", args, err)
		}
	}
}
