package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var generatorBuild struct {
	sync.Once
	path   string
	err    error
	output []byte
}
var generatorTemp string

func TestMain(m *testing.M) {
	var err error
	generatorTemp, err = os.MkdirTemp("", "zenloop-toolgen-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(generatorTemp)
	os.Exit(code)
}

func generatorBinary(t *testing.T) string {
	t.Helper()
	generatorBuild.Do(func() {
		_, file, _, _ := runtime.Caller(0)
		generatorBuild.path = filepath.Join(generatorTemp, "toolgen")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, "go", "build", "-o", generatorBuild.path, ".")
		command.Dir = filepath.Dir(file)
		generatorBuild.output, generatorBuild.err = command.CombinedOutput()
	})
	if generatorBuild.err != nil {
		t.Fatalf("build generator: %v\n%s", generatorBuild.err, generatorBuild.output)
	}
	return generatorBuild.path
}

func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	writeFixture(t, dir, "go.mod", fmt.Sprintf("module example.com/toolfixture\n\ngo 1.26.0\n\nrequire github.com/tfukaza/zenloop/sdk v0.0.0\nreplace github.com/tfukaza/zenloop/sdk => %s\n", filepath.ToSlash(root)))
	sums, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "go.sum", string(sums))
	for path, source := range files {
		writeFixture(t, dir, path, source)
	}
	return dir
}

func writeFixture(t *testing.T, dir, name, source string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
}

func runToolgen(t *testing.T, dir string, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, generatorBinary(t), args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=mod")
	return command.CombinedOutput()
}
func requireGenerate(t *testing.T, dir string, args ...string) {
	t.Helper()
	output, err := runToolgen(t, dir, args...)
	if err != nil {
		t.Fatalf("generate %v: %v\n%s", args, err, output)
	}
}
func testFixture(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "./...")
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=mod")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated tools do not compile or run: %v\n%s", err, output)
	}
}
func goFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}
func assertFilesEqual(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("file count changed: before %v after %v", mapKeys(before), mapKeys(after))
	}
	for name, text := range before {
		if got, ok := after[name]; !ok || !bytes.Equal([]byte(text), []byte(got)) {
			t.Fatalf("file %s changed", name)
		}
	}
}
func mapKeys(values map[string]string) []string {
	var keys []string
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func TestGenerateMissingOutputsAndRuntimeContracts(t *testing.T) {
	dir := fixture(t, map[string]string{"tools.go": typedToolsFixture, "second.go": secondToolFixture, "tools_test.go": runtimeFixture, "external_test.go": externalToolFixture})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	before := goFiles(t, dir)
	requireGenerate(t, dir, "./...")
	assertFilesEqual(t, before, goFiles(t, dir))
	requireGenerate(t, dir, "-check", "./...")
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestCheckAndBootstrapStaleOutput(t *testing.T) {
	dir := fixture(t, map[string]string{"tools.go": secondToolFixture})
	original := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "-check", "./..."); err == nil {
		t.Fatalf("missing output passed check: %s", output)
	}
	assertFilesEqual(t, original, goFiles(t, dir))
	requireGenerate(t, dir, "./...")
	original = goFiles(t, dir)
	// The old generated methods refer to Reverse, which no longer exists.
	writeFixture(t, dir, "tools.go", strings.ReplaceAll(secondToolFixture, "Reverse", "Renamed"))
	stale := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "-check", "./..."); err == nil {
		t.Fatalf("stale output passed check: %s", output)
	}
	assertFilesEqual(t, stale, goFiles(t, dir))
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	if len(goFiles(t, dir)) < 2 {
		t.Fatalf("no generated methods produced; original files: %v", mapKeys(original))
	}
	// Removing the last tool must remove its owned output, but not user files.
	writeFixture(t, dir, "tools.go", "package fixture\n")
	writeFixture(t, dir, "keep.go", "package fixture\nconst Keep = 1\n")
	requireGenerate(t, dir, "./...")
	remaining := goFiles(t, dir)
	if len(remaining) != 2 || remaining["keep.go"] != "package fixture\nconst Keep = 1\n" {
		t.Fatalf("owned cleanup failed or user source changed: %v", mapKeys(remaining))
	}
	requireGenerate(t, dir, "-check", "./...")
}

func TestSelectedPackagesValidateBeforeWriting(t *testing.T) {
	dir := fixture(t, map[string]string{"valid/tool.go": secondToolFixture, "invalid/tool.go": invalidSignatureFixture})
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "./valid", "./invalid"); err == nil {
		t.Fatalf("invalid selected package accepted: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestGenerationRejectsInvalidContracts(t *testing.T) {
	for name, source := range map[string]string{
		"signature":                      invalidSignatureFixture,
		"json option":                    strings.Replace(secondToolFixture, "json:\"text\"", "json:\"text,string\"", 1),
		"schema option":                  strings.Replace(secondToolFixture, "json:\"text\"", "json:\"text\" schema:\"nullable=maybe\"", 1),
		"hook signature":                 secondToolFixture + "\nfunc (Reverse) Describe(string) string { return \"bad\" }\n",
		"definition hook signature":      secondToolFixture + "\nfunc (Reverse) ConfigureDefinition(string) {}\n",
		"pointer hook on value receiver": secondToolFixture + "\nfunc (*Reverse) Describe(tool.DescriptionContext) (string,error) { return \"bad\",nil }\n",
		"method collision":               secondToolFixture + "\nfunc (Reverse) Definition() tool.Definition { return tool.Definition{} }\n",
		"raw without schema":             rawToolFixture,
		"interface field":                unsupportedFieldFixture("any"),
		"bytes field":                    unsupportedFieldFixture("[]byte"),
		"recursive field":                unsupportedFieldFixture("*UnsupportedInput"),
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t, map[string]string{"tool.go": source})
			before := goFiles(t, dir)
			if output, err := runToolgen(t, dir, "./..."); err == nil {
				t.Fatalf("invalid contract accepted: %s", output)
			}
			assertFilesEqual(t, before, goFiles(t, dir))
		})
	}
}

func TestGenerationDoesNotOverwriteUnownedOutput(t *testing.T) {
	dir := fixture(t, map[string]string{"tool.go": secondToolFixture})
	requireGenerate(t, dir, "./...")
	var outputName string
	for name := range goFiles(t, dir) {
		if name != "tool.go" {
			outputName = name
			break
		}
	}
	if outputName == "" {
		t.Fatal("generation did not produce an output file")
	}
	writeFixture(t, dir, outputName, "package fixture\nconst UserAuthored = true\n")
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "./..."); err == nil {
		t.Fatalf("unowned generated destination overwritten: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestRuntimeDefinitionHookSuppliesRawSchemas(t *testing.T) {
	source := rawToolFixture + `
func (Raw) ConfigureDefinition(d *tool.Definition) {
 d.Parameters=map[string]any{"type":"object","properties":map[string]any{"text":map[string]any{"type":"string"}},"required":[]any{"text"},"additionalProperties":false}
 d.OutputSchema=map[string]any{"type":"object","properties":map[string]any{"text":map[string]any{"type":"string"}},"required":[]any{"text"},"additionalProperties":false}
}
`
	dir := fixture(t, map[string]string{"tool.go": source, "tool_test.go": rawRuntimeFixture})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
}

func unsupportedFieldFixture(field string) string {
	return `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
type UnsupportedInput struct { Value ` + field + ` }
const UnsupportedName = "unsupported"
const UnsupportedDescription = "Unsupported has a wire field without a derivable schema."

type Unsupported struct{}
func (Unsupported) Run(ctx tool.Context,input UnsupportedInput)(struct{},error){return struct{}{},ctx.Err()}
`
}

func TestRunReceiverCanBeDeclaredInAnotherFile(t *testing.T) {
	source := strings.ReplaceAll(secondToolFixture, "(Reverse)", "(*Reverse)")
	parts := strings.SplitN(source, "func ", 2)
	declarations := strings.Replace(parts[0], `import "github.com/tfukaza/zenloop/sdk/tool"`, "", 1)
	methods := `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
func ` + parts[1]
	dir := fixture(t, map[string]string{
		"tool.go":    declarations,
		"methods.go": methods,
		"assert_test.go": `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
var _ tool.Tool = (*Reverse)(nil)
`,
	})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
}

func TestToolDeclarationsRejectBuildConstraints(t *testing.T) {
	dir := fixture(t, map[string]string{"base.go": "package fixture\n", "tool.go": "//go:build windows\n\n" + secondToolFixture})
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "./..."); err == nil {
		t.Fatalf("build-constrained tool accepted: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestToolTypesAndMethodsMustBeBuildIndependent(t *testing.T) {
	const metadata = "package fixture\nconst EchoName = \"echo\"\nconst EchoDescription = \"Echo input.\"\n"
	const toolType = "package fixture\ntype Echo struct{}\n"
	const run = `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
func (Echo) Run(ctx tool.Context, input struct{}) (struct{}, error) { return input,ctx.Err() }
`
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"platform type", map[string]string{"meta.go": metadata, "echo_" + runtime.GOOS + ".go": toolType, "run.go": run}},
		{"tagged Run", map[string]string{"meta.go": metadata, "echo.go": toolType, "run.go": "//go:build " + runtime.GOOS + "\n\n" + run}},
		{"platform hook", map[string]string{"meta.go": metadata, "echo.go": toolType, "run.go": run, "hook_" + runtime.GOARCH + ".go": `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
func (Echo) ConfigureDefinition(*tool.Definition) {}
`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixture(t, tc.files)
			before := goFiles(t, dir)
			if output, err := runToolgen(t, dir, "."); err == nil || !bytes.Contains(output, []byte("build-independent")) {
				t.Fatalf("expected build constraint error, got %v: %s", err, output)
			}
			assertFilesEqual(t, before, goFiles(t, dir))
		})
	}
}

func TestCheckDetectsDescriptionAndWireFieldChanges(t *testing.T) {
	dir := fixture(t, map[string]string{"tool.go": secondToolFixture})
	requireGenerate(t, dir, "./...")
	changed := strings.Replace(secondToolFixture, "returns a reversed string.", "reverses user-supplied Unicode text.", 1)
	for _, source := range []string{changed, strings.Replace(changed, `json:"text"`, `json:"message"`, 1)} {
		writeFixture(t, dir, "tool.go", source)
		before := goFiles(t, dir)
		if output, err := runToolgen(t, dir, "-check", "./..."); err == nil {
			t.Fatalf("changed source passed check: %s", output)
		}
		assertFilesEqual(t, before, goFiles(t, dir))
		requireGenerate(t, dir, "./...")
		requireGenerate(t, dir, "-check", "./...")
	}
	testFixture(t, dir)
}

func TestDefinitionHookSupportsTypedCustomJSONContracts(t *testing.T) {
	dir := fixture(t, map[string]string{
		"tool.go": `package fixture
import (
 "encoding/json"
 "github.com/tfukaza/zenloop/sdk/tool"
)
const ExplicitName = "explicit"
const ExplicitDescription = "Echo the explicit object wire representation."
type WireValue struct { Value string }
func (v WireValue) MarshalJSON() ([]byte,error) {
 return json.Marshal(map[string]string{"text":v.Value})
}
func (v *WireValue) UnmarshalJSON(raw []byte) error {
 var wire struct { Text string ` + "`json:\"text\"`" + ` }
 if err:=json.Unmarshal(raw,&wire);err!=nil{return err}
 v.Value=wire.Text
 return nil
}
type Explicit struct{}
func (Explicit) Run(ctx tool.Context,input WireValue)(WireValue,error){return input,ctx.Err()}
func (Explicit) ConfigureDefinition(d *tool.Definition) {
 d.Parameters=map[string]any{"type":"object","properties":map[string]any{"text":map[string]any{"type":"string"}},"required":[]any{"text"},"additionalProperties":false}
 d.OutputSchema=map[string]any{"type":"object","properties":map[string]any{"text":map[string]any{"type":"string"}},"required":[]any{"text"},"additionalProperties":false}
}
`,
		"tool_test.go": `package fixture
import (
 "encoding/json"
 "testing"
 "github.com/tfukaza/zenloop/sdk/model"
 "github.com/tfukaza/zenloop/sdk/tool"
)
func TestExplicitTypedWireContract(t *testing.T) {
 registry,err:=tool.NewRegistry([]tool.Tool{Explicit{}})
 if err!=nil{t.Fatal(err)}
 invoke:=func(raw string)(json.RawMessage,error){value,err:=registry.Invoke(tool.Context{Context:t.Context()},model.NewToolCall(model.ToolCallInput{Name:"explicit",Arguments:json.RawMessage(raw)}));return value.Data,err}
 data,err:=invoke("{\"text\":\"hello\"}")
 if err!=nil||string(data)!="{\"text\":\"hello\"}"{t.Fatalf("typed custom object lost: %v %v",data,err)}
 for _,raw:=range []string{"{}","{\"text\":1}","{\"text\":\"hello\",\"extra\":true}"}{
  if _,err:=invoke(raw);err==nil{t.Fatalf("explicit input schema bypassed: %s",raw)}
 }
}
`,
	})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}
