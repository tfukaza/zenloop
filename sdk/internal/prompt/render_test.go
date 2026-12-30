package prompt

import "testing"

func TestSystem(t *testing.T) {
	const guidance = "Keep <formatted> & quoted guidance."
	const base = "<system-prompt>\n" + guidance + "\n</system-prompt>"

	if got := System(guidance, ""); got != base {
		t.Fatalf("system prompt without workspace = %q", got)
	}
	want := base + "\n<working-directory>\nWorking directory: /tmp/a &amp; &lt;b&gt;\n</working-directory>"
	if got := System(guidance, "/tmp/a & <b>"); got != want {
		t.Fatalf("system prompt = %q, want %q", got, want)
	}
}

func TestTextEscapesMetadataFragments(t *testing.T) {
	const want = "Agent &lt;one&gt;: &#34;a &amp; b&#34;"
	if got := Text("Agent ", "<one>", ": ", `"a & b"`); got != want {
		t.Fatalf("metadata = %q, want %q", got, want)
	}
}
