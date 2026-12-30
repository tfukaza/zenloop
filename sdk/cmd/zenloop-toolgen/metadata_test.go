package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func metadataFixture(metadata string) string {
	return `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
` + metadata + `
// Echo has ordinary Go documentation, not model-facing guidance.
type Echo struct{}
func (Echo) Run(ctx tool.Context,input struct{})(struct{},error){return struct{}{},ctx.Err()}
`
}

func TestToolMetadataUsesPackageStringConstantExpressions(t *testing.T) {
	want := "Find \"*.go\" files in the user's workspace.\n\n    go test ./...\n\nKeep café paths unchanged."
	checks := fmt.Sprintf(`package fixture
import "testing"
func TestExactMetadata(t *testing.T) {
 first:=(Echo{}).Definition()
 if first.Name!="repo_echo"||first.Description!=%s {t.Fatalf("constant metadata changed: %%+v",first)}
 second:=(Grouped{}).Definition()
 if second.Name!="grouped"||second.Description!="\n  Return repository status.\n" {t.Fatalf("grouped metadata changed: %%+v",second)}
}
`, strconv.Quote(want))
	dir := fixture(t, map[string]string{
		"tool.go": metadataFixture(""),
		"metadata.go": `package fixture
import "example.com/toolfixture/guidance"
const (
 EchoName = guidance.Prefix + "echo"
 EchoDescription = guidance.Lead + "\n\n" + guidance.Tail
 GroupedName, GroupedDescription = "grouped", "\n  Return repository status.\n"
)
`,
		"second.go": `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
type Grouped struct{}
func (Grouped) Run(ctx tool.Context,input struct{})(struct{},error){return struct{}{},ctx.Err()}
`,
		"guidance/constants.go": `package guidance
const Prefix = "repo_"
const Lead = "Find \"*.go\" files in the user's workspace."
const Tail = "    go test ./...\n\nKeep café paths unchanged."
`,
		"metadata_test.go": checks,
	})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
	before := goFiles(t, dir)
	command := exec.CommandContext(t.Context(), "gofmt", "-w", filepath.Join(dir, "tool.go"), filepath.Join(dir, "metadata.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("gofmt: %v\n%s", err, output)
	}
	formatted := goFiles(t, dir)
	for name, text := range before {
		if name != "tool.go" && name != "metadata.go" && formatted[name] != text {
			t.Fatalf("formatting sources changed generated output %s", name)
		}
	}
	requireGenerate(t, dir, "-check", "./...")
	assertFilesEqual(t, formatted, goFiles(t, dir))
	testFixture(t, dir)
}

func TestToolMetadataRejectsMissingOrInvalidConstantPairs(t *testing.T) {
	for name, metadata := range map[string]string{
		"missing description": `const EchoName = "echo"`,
		"missing name":        `const EchoDescription = "Return repository status."`,
		"variable name": `var EchoName = "echo"
const EchoDescription = "Return repository status."`,
		"variable description": `const EchoName = "echo"
var EchoDescription = "Return repository status."`,
		"integer name": `const EchoName = 7
const EchoDescription = "Return repository status."`,
		"boolean description": `const EchoName = "echo"
const EchoDescription = true`,
		"invalid name": `const EchoName = "invalid.name"
const EchoDescription = "Return repository status."`,
		"empty name": `const EchoName = ""
const EchoDescription = "Return repository status."`,
		"empty description": `const EchoName = "echo"
const EchoDescription = ""`,
		"whitespace description": `const EchoName = "echo"
const EchoDescription = " \n\t "`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t, map[string]string{"tool.go": metadataFixture(metadata)})
			before := goFiles(t, dir)
			if output, err := runToolgen(t, dir, "./..."); err == nil {
				t.Fatalf("invalid constant metadata accepted: %s", output)
			}
			assertFilesEqual(t, before, goFiles(t, dir))
		})
	}
}

func TestGoCommentsDoNotAffectConstantToolMetadata(t *testing.T) {
	metadata := `const EchoName = "echo"
const EchoDescription = "Return repository status."`
	source := metadataFixture(metadata)
	dir := fixture(t, map[string]string{"tool.go": source})
	requireGenerate(t, dir, "./...")
	changed := strings.Replace(source, "Echo has ordinary Go documentation, not model-facing guidance.", "Echo has revised implementation documentation.", 1)
	writeFixture(t, dir, "tool.go", changed)
	before := goFiles(t, dir)
	requireGenerate(t, dir, "-check", "./...")
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestImportedConstantChangesStaleToolMetadata(t *testing.T) {
	source := strings.Replace(metadataFixture(""), `import "github.com/tfukaza/zenloop/sdk/tool"`, `import (
"github.com/tfukaza/zenloop/sdk/tool"
"example.com/toolfixture/guidance"
)
const EchoName = "echo"
const EchoDescription = guidance.Description`, 1)
	dir := fixture(t, map[string]string{"tool.go": source, "guidance/description.go": "package guidance\nconst Description = \"Original guidance.\"\n"})
	requireGenerate(t, dir, "./...")
	writeFixture(t, dir, "guidance/description.go", "package guidance\nconst Description = \"Revised guidance.\"\n")
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "-check", "./..."); err == nil {
		t.Fatalf("changed imported constant passed check: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
}

func TestProductionToolCannotUseTestOnlyMetadata(t *testing.T) {
	dir := fixture(t, map[string]string{
		"tool.go":          metadataFixture(`const EchoName = "echo"`),
		"metadata_test.go": "package fixture\nconst EchoDescription = \"Test-only description.\"\n",
	})
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "."); err == nil {
		t.Fatalf("production adapter accepted test-only metadata: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestToolMetadataMustBeBuildIndependent(t *testing.T) {
	for _, kind := range []string{"build constraint", "platform filename"} {
		for _, field := range []string{"name", "description"} {
			t.Run(kind+"/"+field, func(t *testing.T) {
				ordinary := `const EchoDescription = "Return repository status."`
				constrained := `const EchoName = "echo"`
				if field == "description" {
					ordinary, constrained = constrained, ordinary
				}
				filename := "metadata.go"
				content := "package fixture\n" + constrained + "\n"
				if kind == "build constraint" {
					content = "//go:build " + runtime.GOOS + "\n\n" + content
				} else {
					filename = "metadata_" + runtime.GOOS + ".go"
				}
				// Use the current OS so metadata is otherwise valid and available to the type checker.
				dir := fixture(t, map[string]string{"tool.go": metadataFixture(ordinary), filename: content})
				before := goFiles(t, dir)
				if output, err := runToolgen(t, dir, "./..."); err == nil {
					t.Fatalf("build-dependent metadata accepted: %s", output)
				}
				assertFilesEqual(t, before, goFiles(t, dir))
			})
		}
	}
}

func TestOrdinaryMetadataFilenameMayContainOSName(t *testing.T) {
	dir := fixture(t, map[string]string{
		"tool.go":                   metadataFixture(""),
		"metadata_linux_helpers.go": "package fixture\nconst EchoName = \"echo\"\nconst EchoDescription = \"Return repository status.\"\n",
	})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}
