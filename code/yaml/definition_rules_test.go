package yaml_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

const (
	reviewerMarkdown = "---\nname: reviewer\ndescription: Review work\n---\nReview it."
	reviewTeam       = "version: 1\nkind: Team\nname: review\ndescription: Review team\nlead: lead\nroles:\n  - {name: lead, agent: 'agent:reviewer', instruction: Lead}\n"
	buildWorkflow    = "version: 1\nkind: Workflow\nname: build\ndescription: Build flow\nsteps:\n  - name: s\n    invoke: {definition: 'agent:reviewer'}\n"
	agentYAML        = "version: 1\nkind: Agent\nname: a\n"
)

// writeProjectFiles writes exact file contents below the project's .zenloop directory.
func writeProjectFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(dir, ".zenloop", name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// definitionRow is one project layout and what ListDefinitions makes of it.
type definitionRow struct {
	name  string
	files map[string]string
	// listed holds the accepted definitions as Kind:Name; rejected holds
	// fragments that the error must contain.
	listed   []string
	rejected []string
}

func runDefinitionRows(t *testing.T, rows []definitionRow) {
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeProjectFiles(t, dir, tc.files)
			definitions, err := codeyaml.ListDefinitions(t.Context(), dir)
			if len(tc.rejected) == 0 {
				var listed []string
				for _, definition := range definitions {
					listed = append(listed, definition.Kind+":"+definition.Name)
				}
				if err != nil || !slices.Equal(listed, tc.listed) {
					t.Fatalf("listed %v, %v; want %v", listed, err, tc.listed)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted %+v", definitions)
			}
			for _, fragment := range tc.rejected {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("error %q lacks %q", err, fragment)
				}
			}
		})
	}
}

// replaceIn returns a replacer that fails the test when a fixture lacks the
// text to replace, so a row cannot silently test the unchanged fixture.
func replaceIn(t *testing.T) func(text, old, new string) string {
	return func(text, old, new string) string {
		t.Helper()
		if !strings.Contains(text, old) {
			t.Fatalf("fixture %q lacks %q", text, old)
		}
		return strings.ReplaceAll(text, old, new)
	}
}

// sized pads a YAML document with a trailing comment to an exact byte length.
func sized(text string, size int) string {
	return text + "#" + strings.Repeat("x", size-len(text)-2) + "\n"
}

func TestListDefinitionsReportsEachDefinition(t *testing.T) {
	dir := t.TempDir()
	writeProjectFiles(t, dir, map[string]string{
		"agents/reviewer.md":   reviewerMarkdown,
		"team/review.yaml":     reviewTeam,
		"workflows/build.yaml": buildWorkflow,
	})
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []api.Definition{
		{Kind: "Agent", Name: "reviewer", Description: "Review work", Path: filepath.Join(root, ".zenloop/agents/reviewer.md")},
		{Kind: "Team", Name: "review", Description: "Review team", Path: filepath.Join(root, ".zenloop/team/review.yaml")},
		{Kind: "Workflow", Name: "build", Description: "Build flow", Path: filepath.Join(root, ".zenloop/workflows/build.yaml")},
	}
	got, err := codeyaml.ListDefinitions(t.Context(), dir)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("definitions = %+v, %v; want %+v", got, err, want)
	}
}

func TestListDefinitionsAppliesCatalogRules(t *testing.T) {
	replace := replaceIn(t)
	runDefinitionRows(t, []definitionRow{
		{name: "ignored files", files: map[string]string{
			"agents/reviewer.md": reviewerMarkdown, "agents/readme.txt": "x", "team/notes.md": "not yaml: [",
			"workflows/old.yml": "not yaml: [", "team/nested/x.yaml": "not yaml: [",
		}, listed: []string{"Agent:reviewer"}},
		{name: "one name in three kinds", files: map[string]string{
			"agents/review.md":      replace(reviewerMarkdown, "name: reviewer", "name: review"),
			"team/review.yaml":      replace(reviewTeam, "agent:reviewer", "agent:review"),
			"workflows/review.yaml": replace(replace(buildWorkflow, "name: build", "name: review"), "agent:reviewer", "agent:review"),
		}, listed: []string{"Agent:review", "Team:review", "Workflow:review"}},
		{name: "helper by explicit path", files: map[string]string{
			"team/review.yaml": replace(reviewTeam, "'agent:reviewer'", "./helper.yml"),
			"team/helper.yml":  "version: 1\nkind: Agent\nname: helper\n",
		}, listed: []string{"Team:review"}},
		{name: "agent dotted name", files: map[string]string{"agents/a.yaml": replace(agentYAML, "name: a", "name: code.reviewer")}, listed: []string{"Agent:code.reviewer"}},
		{name: "agent fractional version", files: map[string]string{"agents/a.yaml": replace(agentYAML, "version: 1", "version: 1.5")}, listed: []string{"Agent:a"}},
		{name: "team float version", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": replace(reviewTeam, "version: 1", "version: 1.0")}, listed: []string{"Agent:reviewer", "Team:review"}},
		{name: "team null description", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": replace(reviewTeam, "description: Review team", "description: null")}, listed: []string{"Agent:reviewer", "Team:review"}},
		{name: "workflow null input", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": buildWorkflow + "inputs:\n  patch:\n"}, listed: []string{"Agent:reviewer", "Workflow:build"}},
		{name: "file at size limit", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": sized(buildWorkflow, 1<<20)}, listed: []string{"Agent:reviewer", "Workflow:build"}},

		{name: "team in agents", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "agents/review.yaml": reviewTeam}, rejected: []string{"expected kind Agent"}},
		{name: "workflow in team", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/build.yaml": buildWorkflow}, rejected: []string{"expected kind Team"}},
		{name: "team in workflows", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/review.yaml": reviewTeam}, rejected: []string{"expected kind Workflow"}},
		{name: "duplicate agent", files: map[string]string{"agents/a.md": reviewerMarkdown, "agents/b.yaml": replace(agentYAML, "name: a", "name: reviewer")}, rejected: []string{"duplicate agent:reviewer"}},
		{name: "agent quoted version", files: map[string]string{"agents/a.yaml": replace(agentYAML, "version: 1", `version: "1"`)}, rejected: []string{"cannot unmarshal", "into int"}},
		{name: "missing kind", files: map[string]string{"agents/a.yaml": replace(agentYAML, "kind: Agent\n", "")}, rejected: []string{`unknown definition kind ""`}},
		{name: "lowercase kind", files: map[string]string{"agents/a.yaml": replace(agentYAML, "kind: Agent", "kind: agent")}, rejected: []string{`unknown definition kind "agent"`}},
		{name: "kind alias uses anchor name", files: map[string]string{"agents/a.yaml": "name: &k Agent\nkind: *k\nversion: 1\n"}, rejected: []string{`unknown definition kind "k"`}},
		{name: "kind alias to another kind", files: map[string]string{"agents/a.yaml": "name: &Agent Team\nkind: *Agent\nversion: 1\n"}, rejected: []string{"requires version"}},
		{name: "team dotted name", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": replace(reviewTeam, "name: review", "name: re.view")}, rejected: []string{`invalid Team name "re.view"`}},
		{name: "workflow leading digit", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": replace(buildWorkflow, "name: build", "name: 1build")}, rejected: []string{`invalid Workflow name "1build"`}},
		{name: "agent null", files: map[string]string{"agents/a.yaml": agentYAML + "description: null\n"}, rejected: []string{"null values are not supported (line 4)"}},
		{name: "null inside schema", files: map[string]string{"agents/a.yaml": agentYAML + "output_schema: {type: object, properties: {a: {default: null}}}\n"}, rejected: []string{"null values are not supported (line 4)"}},
		{name: "frontmatter null", files: map[string]string{"agents/a.md": "---\nname: reviewer\ndescription: null\n---\n"}, rejected: []string{"null values are not supported (line 2)"}},
		{name: "workflow numeric key", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": replace(buildWorkflow, "description: Build flow", "inputs: {1: x}")}, rejected: []string{"keys must be strings (line 4)"}},
		{name: "merge key", files: map[string]string{"agents/a.yaml": "version: 1\nkind: Agent\nname: r\nmodel: &m {id: x}\ncompaction:\n  model:\n    <<: *m\n"}, rejected: []string{"keys must be strings (line 7)"}},
		{name: "two team documents", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": reviewTeam + "---\n" + replace(reviewTeam, "name: review", "name: second")}, rejected: []string{"one YAML document"}},
		{name: "trailing document marker", files: map[string]string{"agents/a.yaml": agentYAML + "---\n"}, rejected: []string{"one YAML document"}},
		{name: "oversized file", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": sized(buildWorkflow, 1<<20+1)}, rejected: []string{"read limit"}},
		{name: "invalid utf8", files: map[string]string{"agents/a.yaml": replace(agentYAML, "name: a", "name: \xff")}, rejected: []string{"UTF-8"}},
		{name: "frontmatter envelope", files: map[string]string{"agents/a.md": "---\nversion: 1\nkind: Agent\nname: a\ndescription: d\n---\n"}, rejected: []string{"field version not found", "field kind not found"}},
		{name: "team with steps", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": reviewTeam + "steps: []\n"}, rejected: []string{"field steps not found"}},
		{name: "reuse selects team", files: map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": reviewTeam, "workflows/build.yaml": replace(buildWorkflow, "{definition: 'agent:reviewer'}", "{definition: 'team:review', reuse: slot}")}, rejected: []string{`"team:review" must select`}},
	})
}

// TestListDefinitionsReportsReaderErrors pins the reader's messages and the
// order in which it reports the faults of one file. The catalog rules table
// covers what is accepted with fragments that do not depend on this wording.
func TestListDefinitionsReportsReaderErrors(t *testing.T) {
	replace := replaceIn(t)
	const secondDocument = "---\nname: second\n"
	agent := func(text string) map[string]string { return map[string]string{"agents/a.yaml": text} }
	team := func(text string) map[string]string {
		return map[string]string{"agents/reviewer.md": reviewerMarkdown, "team/review.yaml": text}
	}
	flow := func(text string) map[string]string {
		return map[string]string{"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": text}
	}
	markdown := func(text string) map[string]string { return map[string]string{"agents/a.md": text} }
	const frontmatter = "---\nname: a\ndescription: d\n"
	const (
		agentHeader    = "Agent definition requires version: 1 and kind: Agent"
		teamHeader     = "Team definition requires version: 1 and kind: Team"
		workflowHeader = "Workflow definition requires version: 1 and kind: Workflow"
		notMapping     = "document must be a YAML mapping"
		oneDocument    = "must contain exactly one YAML document"
	)
	runDefinitionRows(t, []definitionRow{
		// A team or workflow may hold null values, but its document may not be one.
		{name: "team tagged null", files: team("!!null\n" + reviewTeam), rejected: []string{"team/review.yaml: " + notMapping}},
		{name: "team long null tag", files: team("!<tag:yaml.org,2002:null>\n" + reviewTeam), rejected: []string{"team/review.yaml: " + notMapping}},
		{name: "workflow tagged null", files: flow("--- !!null\n" + buildWorkflow), rejected: []string{"workflows/build.yaml: " + notMapping}},
		{name: "team tagged null with version 2", files: team("!!null\n" + replace(reviewTeam, "version: 1", "version: 2")), rejected: []string{notMapping}},
		{name: "team tagged null with two documents", files: team("!!null\n" + reviewTeam + secondDocument), rejected: []string{oneDocument}},
		{name: "tagged null with unsupported kind", files: agent("!!null\n" + replace(agentYAML, "kind: Agent", "kind: Pipeline")), rejected: []string{`unknown definition kind "Pipeline"`}},
		{name: "agent tagged null", files: agent("!!null\n" + agentYAML), rejected: []string{"null values are not supported (line 1)"}},

		// One file with two faults reports the one checked first: keys and
		// aliases, a second document, the kind, agent nulls, unknown fields,
		// the header, then the name.
		{name: "repeated key and two documents", files: team(reviewTeam + "lead: other\n" + secondDocument), rejected: []string{`duplicate key "lead" (line 8)`}},
		{name: "two documents and unsupported kind", files: agent(replace(agentYAML, "kind: Agent", "kind: Pipeline") + secondDocument), rejected: []string{oneDocument}},
		{name: "unsupported kind and null", files: agent(replace(agentYAML, "kind: Agent", "kind: Pipeline") + "description: null\n"), rejected: []string{`unknown definition kind "Pipeline"`}},
		{name: "agent null and numeric key", files: agent(agentYAML + "description: null\nexecution: {1: {mode: task}}\n"), rejected: []string{"keys must be strings (line 5)"}},
		{name: "agent null and unknown field", files: agent(agentYAML + "description: null\nmystery: true\n"), rejected: []string{"null values are not supported (line 4)"}},
		{name: "team unknown field and version 2", files: team(replace(reviewTeam, "version: 1", "version: 2") + "mystery: true\n"), rejected: []string{"field mystery not found"}},
		{name: "team version 2 and dotted name", files: team(replace(replace(reviewTeam, "version: 1", "version: 2"), "name: review", "name: re.view")), rejected: []string{teamHeader}},
		{name: "agent version 2 and no name", files: agent("version: 2\nkind: Agent\n"), rejected: []string{agentHeader}},

		{name: "agent no version", files: agent(replace(agentYAML, "version: 1\n", "")), rejected: []string{agentHeader}},
		{name: "agent version 2", files: agent(replace(agentYAML, "version: 1", "version: 2")), rejected: []string{agentHeader}},
		{name: "team no version", files: team(replace(reviewTeam, "version: 1\n", "")), rejected: []string{teamHeader}},
		{name: "team version 2", files: team(replace(reviewTeam, "version: 1", "version: 2")), rejected: []string{teamHeader}},
		{name: "team quoted version", files: team(replace(reviewTeam, "version: 1", `version: "1"`)), rejected: []string{"cannot unmarshal", "into int"}},
		{name: "workflow no version", files: flow(replace(buildWorkflow, "version: 1\n", "")), rejected: []string{workflowHeader}},
		{name: "workflow version 2", files: flow(replace(buildWorkflow, "version: 1", "version: 2")), rejected: []string{workflowHeader}},
		{name: "workflow quoted version", files: flow(replace(buildWorkflow, "version: 1", `version: "1"`)), rejected: []string{"cannot unmarshal", "into int"}},
		{name: "sequence kind", files: agent(replace(agentYAML, "kind: Agent", "kind: [Agent]")), rejected: []string{`unknown definition kind ""`}},
		{name: "agent no name", files: agent(replace(agentYAML, "name: a\n", "")), rejected: []string{"Agent definition requires a name"}},
		{name: "agent blank name", files: agent(replace(agentYAML, "name: a", "name: ' '")), rejected: []string{"Agent definition requires a name"}},
		{name: "team no name", files: team(replace(reviewTeam, "name: review\n", "")), rejected: []string{`invalid Team name ""`}},
		{name: "team identifier name", files: team(replace(reviewTeam, "name: review", "name: Review_2-b")), listed: []string{"Agent:reviewer", "Team:Review_2-b"}},
		{name: "workflow no name", files: flow(replace(buildWorkflow, "name: build\n", "")), rejected: []string{`invalid Workflow name ""`}},
		{name: "agent with team field", files: agent(agentYAML + "lead: reviewer\n"), rejected: []string{"field lead not found"}},
		{name: "workflow with team field", files: flow(buildWorkflow + "roles: []\n"), rejected: []string{"field roles not found"}},

		{name: "empty file", files: agent(""), rejected: []string{"agents/a.yaml: " + notMapping}},
		{name: "empty frontmatter", files: map[string]string{"agents/a.md": "---\n---\nBody"}, rejected: []string{"agents/a.md: " + notMapping}},
		{name: "two documents", files: agent(agentYAML + secondDocument), rejected: []string{"agents/a.yaml: " + oneDocument}},
		{name: "role selects workflow", files: map[string]string{
			"agents/reviewer.md": reviewerMarkdown, "workflows/build.yaml": buildWorkflow,
			"team/review.yaml": replace(reviewTeam, "agent:reviewer", "workflow:build"),
		}, rejected: []string{`"workflow:build" must select an Agent definition`}},

		// The root configuration and Markdown frontmatter reject null values and
		// are decoded in one pass; these rows use frontmatter.
		{name: "document marker only", files: agent("---\n"), rejected: []string{"agents/a.yaml: " + notMapping}},
		{name: "sequence frontmatter", files: markdown("---\n[read]\n---\n"), rejected: []string{"agents/a.md: " + notMapping}},
		{name: "scalar frontmatter", files: markdown("---\ntext\n---\n"), rejected: []string{"agents/a.md: " + notMapping}},
		{name: "nested repeated key", files: markdown(frontmatter + "limits:\n  max_model_calls: 1\n  max_model_calls: 2\n---\n"), rejected: []string{`duplicate key "max_model_calls" (line 5)`}},
		{name: "empty value", files: markdown(frontmatter + "tools:\n---\n"), rejected: []string{"null values are not supported (line 3)"}},
		{name: "nested null", files: markdown(frontmatter + "model:\n  id: null\n---\n"), rejected: []string{"null values are not supported (line 4)"}},
		{name: "null list entry", files: markdown(frontmatter + "skills: [null]\n---\n"), rejected: []string{"null values are not supported (line 3)"}},
		{name: "aliased null", files: markdown("---\nname: a\ndescription: &shared null\nsubagent_lifetime: *shared\n---\n"), rejected: []string{"null values are not supported (line 2)"}},
		{name: "cyclic alias", files: markdown(frontmatter + "tools: &tools [*tools]\n---\n"), rejected: []string{"document contains a cyclic YAML alias"}},
		{name: "nested unknown field", files: markdown(frontmatter + "model:\n  mystery: true\n---\n"), rejected: []string{"field mystery not found"}},
		{name: "word duration", files: markdown(frontmatter + "limits:\n  model_timeout: eventually\n---\n"), rejected: []string{"eventually"}},
		{name: "numeric duration", files: markdown(frontmatter + "limits:\n  tool_timeout: 123\n---\n"), rejected: []string{"123"}},

		{name: "markdown without frontmatter", files: markdown("name: reviewer\ndescription: Review\n"), rejected: []string{"agent file must start with YAML frontmatter"}},
		{name: "markdown leading line", files: markdown("\n---\nname: reviewer\ndescription: Review\n---\n"), rejected: []string{"agent file must start with YAML frontmatter"}},
		{name: "markdown never closed", files: markdown("---\nname: reviewer\ndescription: Review\n"), rejected: []string{"unclosed YAML frontmatter"}},
		{name: "markdown opening delimiter only", files: markdown("---"), rejected: []string{"unclosed YAML frontmatter"}},
		{name: "markdown no name", files: markdown("---\ndescription: Review\n---\n"), rejected: []string{"agent frontmatter requires a nonblank name"}},
		{name: "markdown blank name", files: markdown("---\nname: ' '\ndescription: Review\n---\n"), rejected: []string{"agent frontmatter requires a nonblank name"}},
		{name: "markdown no description", files: markdown("---\nname: reviewer\n---\n"), rejected: []string{"agent frontmatter requires a nonblank description"}},
		{name: "markdown blank description", files: markdown("---\nname: reviewer\ndescription: ''\n---\n"), rejected: []string{"agent frontmatter requires a nonblank description"}},
		{name: "markdown unknown field", files: markdown(frontmatter + "mode: task\n---\n"), rejected: []string{"field mode not found"}},
		{name: "markdown prompt in frontmatter", files: markdown(frontmatter + "system_prompt: ''\n---\nBody"), rejected: []string{"agent frontmatter cannot contain system_prompt"}},
		{name: "markdown two documents", files: markdown("---\nname: reviewer\n--- {description: Review}\n---\n"), rejected: []string{"agents/a.md: " + oneDocument}},
		{name: "markdown text after document end", files: markdown("---\nname: reviewer\n...\nname: other\ndescription: Review\n---\n"), rejected: []string{"yaml: line 2:"}},
		{name: "frontmatter at size limit", files: markdown(sized(frontmatter, 4+64<<10) + "---\nBody"), listed: []string{"Agent:a"}},
		{name: "frontmatter over size limit", files: markdown(sized(frontmatter, 5+64<<10) + "---\nBody"), rejected: []string{"frontmatter exceeds 65536 bytes"}},

		{name: "agent at size limit", files: agent(sized(agentYAML, 1<<20)), listed: []string{"Agent:a"}},
		{name: "agent over size limit", files: agent(sized(agentYAML, 1<<20+1)), rejected: []string{"agents/a.yaml: file exceeds read limit of 1048576 bytes"}},
		{name: "team at size limit", files: team(sized(reviewTeam, 1<<20)), listed: []string{"Agent:reviewer", "Team:review"}},
		{name: "team over size limit", files: team(sized(reviewTeam, 1<<20+1)), rejected: []string{"team/review.yaml: file exceeds read limit of 1048576 bytes"}},
	})
}

func TestLoadKeepsMarkdownAgentBody(t *testing.T) {
	const frontmatter = "---\nname: reviewer\ndescription: Reviews code\n---"
	for _, tc := range []struct {
		name, text string
		prompt     *string
	}{
		{name: "closing delimiter ends the file", text: frontmatter},
		{name: "empty body", text: frontmatter + "\n"},
		{name: "blank body", text: frontmatter + "\n \t\n"},
		{name: "body", text: frontmatter + "\n\nReview carefully.\n", prompt: new("\nReview carefully.\n")},
		{name: "body repeats the delimiter", text: frontmatter + "\nIntro\n---\nMore\n", prompt: new("Intro\n---\nMore\n")},
		{name: "CRLF", text: "---\r\nname: reviewer\r\ndescription: Reviews code\r\n---\r\nBody\r\n", prompt: new("Body\r\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeProjectFiles(t, dir, map[string]string{"agents/reviewer.md": tc.text})
			config, err := codeyaml.Load(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			agent, found := config.Agents["reviewer"]
			got := agent.SystemPrompt
			if !found || (got == nil) != (tc.prompt == nil) || (got != nil && *got != *tc.prompt) {
				t.Fatalf("found=%t prompt=%v, want %v", found, got, tc.prompt)
			}
			// An agent without a body inherits the baseline prompt.
			baseline := code.DefaultAgentConfig()
			baseline.SystemPrompt = "baseline"
			resolved, err := code.ResolveAgentConfig(baseline, agent)
			if err != nil {
				t.Fatal(err)
			}
			want := "baseline"
			if tc.prompt != nil {
				want = *tc.prompt
			}
			if resolved.Name != "reviewer" || resolved.Description != "Reviews code" || resolved.SystemPrompt != want {
				t.Fatalf("resolved agent: %+v", resolved)
			}
		})
	}
}

func TestLoadSharesAliasedYAMLValues(t *testing.T) {
	dir := t.TempDir()
	writeProjectFiles(t, dir, map[string]string{"agents/reviewer.md": "---\nname: &shared reviewer\ndescription: *shared\n---\n"})
	config, err := codeyaml.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	agent := config.Agents["reviewer"]
	if agent.Name == nil || agent.Description == nil || *agent.Name != "reviewer" || *agent.Description != "reviewer" {
		t.Fatalf("shared alias changed values: %#v", agent)
	}
}

// TestListDefinitionsBoundsAliasExpansion reads the document in a child
// process, so a validation regression cannot leave an exponentially expanding
// decoder behind in the main test process.
func TestListDefinitionsBoundsAliasExpansion(t *testing.T) {
	const fixtureEnv = "ZENLOOP_TEST_YAML_ALIAS_FIXTURE"
	if dir := os.Getenv(fixtureEnv); dir != "" {
		if _, err := codeyaml.ListDefinitions(t.Context(), dir); err == nil {
			t.Fatal("invalid alias document accepted")
		}
		return
	}
	var document strings.Builder
	document.WriteString("---\nname: a\ndescription: d\nbase: &n0 [value]\n")
	for i := 1; i <= 35; i++ {
		fmt.Fprintf(&document, "n%d: &n%d [*n%d, *n%d]\n", i, i, i-1, i-1)
	}
	document.WriteString("---\n")
	dir := t.TempDir()
	writeProjectFiles(t, dir, map[string]string{"agents/a.md": document.String()})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestListDefinitionsBoundsAliasExpansion$")
	cmd.Env = append(os.Environ(), fixtureEnv+"="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("alias validation failed or exceeded deadline: %v\n%s", err, output)
	}
}

func TestLoadRootConfigHasNoDefinitionHeader(t *testing.T) {
	dir := t.TempDir()
	writeProjectFiles(t, dir, map[string]string{"config.yaml": "defaults: {}\n"})
	if _, err := codeyaml.Load(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	writeProjectFiles(t, dir, map[string]string{"config.yaml": "version: 1\ndefaults: {}\n"})
	if _, err := codeyaml.Load(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "invalid configuration") {
		t.Fatalf("root config with a definition header: %v", err)
	}
}
