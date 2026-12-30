package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedMethodCollisionInAnotherFile(t *testing.T) {
	dir := fixture(t, map[string]string{
		"tool.go": secondToolFixture,
		"collision.go": `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
func (Reverse) Definition() tool.Definition { return tool.Definition{} }
`,
	})
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "./..."); err == nil {
		t.Fatalf("cross-file generated-method collision accepted: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestLocalToolDependencyBootstrapsWithoutOutput(t *testing.T) {
	dependency := strings.Replace(secondToolFixture, "package fixture", "package dependency", 1)
	dir := fixture(t, map[string]string{
		"dependency/tool.go": dependency,
		"consumer/use.go": `package consumer
import (
 "github.com/tfukaza/zenloop/sdk/tool"
 "example.com/toolfixture/dependency"
)
func Tools() []tool.Tool { return []tool.Tool{dependency.Reverse{}} }
`,
	})
	// Only select the consumer: its local tool dependency must be discovered too.
	requireGenerate(t, dir, "./consumer")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./consumer")
}

func TestBootstrapDoesNotMaskActualPackageTypeErrors(t *testing.T) {
	dir := fixture(t, map[string]string{
		"tool.go":    secondToolFixture,
		"invalid.go": "package fixture\nvar Broken int = \"not an integer\"\n",
	})
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "./..."); err == nil {
		t.Fatalf("real package type error hidden by bootstrap stubs: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
}

func TestGeneratedImportsDisambiguatePackageNames(t *testing.T) {
	dir := fixture(t, map[string]string{
		"jsonwire/input.go": `package json
type Input struct { Text string ` + "`json:\"text\"`" + ` }
`,
		"fmtwire/input.go": `package fmt
type Input struct { Text string ` + "`json:\"text\"`" + ` }
`,
		"toolwire/input.go": `package tool
type Input struct { Text string ` + "`json:\"text\"`" + ` }
`,
		"tool.go": `package fixture
import (
 "github.com/tfukaza/zenloop/sdk/tool"
 jsonwire "example.com/toolfixture/jsonwire"
 toolwire "example.com/toolfixture/toolwire"
 fmtwire "example.com/toolfixture/fmtwire"
)
const JSONInputName = "json_input"
const JSONInputDescription = "JSONInput receives a type from a package named json."

type JSONInput struct{}
func (JSONInput) Run(ctx tool.Context,input jsonwire.Input)(struct{},error){return struct{}{},ctx.Err()}
const ToolInputName = "tool_input"
const ToolInputDescription = "ToolInput receives a type from another package named tool."

type ToolInput struct{}
func (ToolInput) Run(ctx tool.Context,input toolwire.Input)(struct{},error){return struct{}{},ctx.Err()}
const FmtInputName = "fmt_input"
const FmtInputDescription = "FmtInput receives a type whose package collides with standard fmt."

type FmtInput struct{}
func (FmtInput) Run(ctx tool.Context,input fmtwire.Input)(struct{},error){return struct{}{},ctx.Err()}
`,
	})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}

func TestRemovingLastTestSourceCleansOwnedTestOutputs(t *testing.T) {
	local := strings.NewReplacer("Reverse", "LocalTool", "TextInput", "LocalInput", "TextOutput", "LocalOutput", `"reverse"`, `"local"`).Replace(secondToolFixture)
	external := `package fixture_test
import "github.com/tfukaza/zenloop/sdk/tool"
const ExternalOnlyName = "external_only"
const ExternalOnlyDescription = "ExternalOnly exists only in the external test package."

type ExternalOnly struct{}
func (ExternalOnly) Run(ctx tool.Context,input struct{})(struct{},error){return struct{}{},ctx.Err()}
`
	dir := fixture(t, map[string]string{"tool.go": secondToolFixture, "local_test.go": local, "external_test.go": external})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	for _, name := range []string{"local_test.go", "external_test.go"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	before := goFiles(t, dir)
	if output, err := runToolgen(t, dir, "-check", "./..."); err == nil {
		t.Fatalf("stale generated test outputs passed check: %s", output)
	}
	assertFilesEqual(t, before, goFiles(t, dir))
	requireGenerate(t, dir, "./...")
	for name := range goFiles(t, dir) {
		if strings.HasSuffix(name, "_test.go") {
			t.Fatalf("stale owned test output remains: %s", name)
		}
	}
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}

func TestConstraintsCannotContradictGoWireTypes(t *testing.T) {
	for name, field := range map[string]string{
		"string numeric constraint": `string ` + "`schema:\"minimum=1\"`",
		"integer string constraint": `int ` + "`schema:\"minLength=1\"`",
		"uint8 widened maximum":     `uint8 ` + "`schema:\"maximum=256\"`",
		"int8 widened minimum":      `int8 ` + "`schema:\"minimum=-129\"`",
		"reversed bounds":           `int ` + "`schema:\"minimum=3,maximum=2\"`",
		"removed float bound":       `float64 ` + "`schema:\"maximum=none\"`",
		"removed then widened":      `uint8 ` + "`schema:\"maximum=none,maximum=256\"`",
		"maximum below removed":     `int8 ` + "`schema:\"minimum=none,maximum=-200\"`",
		"minimum above removed":     `uint8 ` + "`schema:\"maximum=none,minimum=300\"`",
		"nullable below removed":    `*int8 ` + "`schema:\"minimum=none,maximum=-200\"`",
		"repeated constraint":       `int ` + "`schema:\"minimum=1,minimum=2\"`",
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t, map[string]string{"tool.go": unsupportedFieldFixture(field)})
			before := goFiles(t, dir)
			if output, err := runToolgen(t, dir, "./..."); err == nil {
				t.Fatalf("contradictory constraint accepted: %s", output)
			}
			assertFilesEqual(t, before, goFiles(t, dir))
		})
	}
}

func TestUnrelatedPackageNamedToolBootstraps(t *testing.T) {
	source := strings.Replace(secondToolFixture, "package fixture", "package tool", 1)
	source = strings.Replace(source, `import "github.com/tfukaza/zenloop/sdk/tool"`, `import sdktool "github.com/tfukaza/zenloop/sdk/tool"`, 1)
	source = strings.ReplaceAll(source, "tool.Context", "sdktool.Context")
	dir := fixture(t, map[string]string{
		"tool.go": source,
		"assert_test.go": `package tool
import sdktool "github.com/tfukaza/zenloop/sdk/tool"
var _ sdktool.Tool = Reverse{}
`,
	})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}

func TestContextAliasHasCanonicalToolSignature(t *testing.T) {
	source := strings.Replace(secondToolFixture, "Run(ctx tool.Context", "Run(ctx C", 1)
	source += "\ntype C = tool.Context\n"
	dir := fixture(t, map[string]string{"tool.go": source})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}

func TestNullableConstraintOrderPreservesNumericBounds(t *testing.T) {
	source := `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
type NumericFirstInput struct { Value *int8 ` + "`json:\"value\" schema:\"minimum=0,nullable=false\"`" + ` }
type NullableFirstInput struct { Value *int8 ` + "`json:\"value\" schema:\"nullable=false,minimum=0\"`" + ` }
const NumericFirstName = "numeric_first"
const NumericFirstDescription = "NumericFirst constrains before removing nullability."

type NumericFirst struct{}
func (NumericFirst) Run(ctx tool.Context,input NumericFirstInput)(struct{},error){return struct{}{},ctx.Err()}
const NullableFirstName = "nullable_first"
const NullableFirstDescription = "NullableFirst removes nullability before constraining."

type NullableFirst struct{}
func (NullableFirst) Run(ctx tool.Context,input NullableFirstInput)(struct{},error){return struct{}{},ctx.Err()}
`
	runtime := `package fixture
import (
 "encoding/json"
 "reflect"
 "testing"
 "github.com/tfukaza/zenloop/sdk/model"
 "github.com/tfukaza/zenloop/sdk/tool"
)
func TestConstraintOrder(t *testing.T) {
 first,second:=NumericFirst{}.Definition(),NullableFirst{}.Definition()
 if !reflect.DeepEqual(first.Parameters,second.Parameters){t.Fatalf("schema tag order changed semantics: %+v vs %+v",first.Parameters,second.Parameters)}
 registry,err:=tool.NewRegistry([]tool.Tool{NumericFirst{},NullableFirst{}});if err!=nil{t.Fatal(err)}
 for _,name:=range []string{"numeric_first","nullable_first"}{
  for _,value:=range []struct { raw string; valid bool }{{"0",true},{"127",true},{"-1",false},{"128",false},{"null",false}}{
   call:=model.NewToolCall(model.ToolCallInput{Name:name,Arguments:json.RawMessage("{\"value\":"+value.raw+"}")})
   data,err:=registry.Invoke(tool.Context{Context:t.Context()},call)
   if value.valid&&err!=nil{t.Fatalf("%s rejected %s: %v",name,value.raw,err)}
   if !value.valid&&err==nil{t.Fatalf("%v accepted invalid %v: %v",name,value.raw,data)}
  }
 }
}
`
	dir := fixture(t, map[string]string{"tool.go": source, "tool_test.go": runtime})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
}

func TestNoneRemovesIntegerBoundDerivedFromGoType(t *testing.T) {
	source := `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
type OpenInput struct {
 Limit *int ` + "`json:\"limit,omitempty\" schema:\"nullable=false,minimum=1,maximum=none\"`" + `
 Small int8 ` + "`json:\"small\" schema:\"maximum=none,minimum=none\"`" + `
 Nullable *int8 ` + "`json:\"nullable\" schema:\"minimum=none\"`" + `
}
const OpenName = "open"
const OpenDescription = "Open advertises integers without bounds derived from Go types."

type Open struct{}
func (Open) Run(ctx tool.Context,input OpenInput)(struct{},error){return struct{}{},ctx.Err()}
`
	runtime := `package fixture
import (
 "encoding/json"
 "testing"
 "github.com/tfukaza/zenloop/sdk/model"
 "github.com/tfukaza/zenloop/sdk/tool"
)
func TestOpenBounds(t *testing.T) {
 raw,err:=json.Marshal(Open{}.Definition().Parameters["properties"]);if err!=nil{t.Fatal(err)}
 const want = ` + "`" + `{"limit":{"minimum":1,"type":"integer"},"nullable":{"anyOf":[{"maximum":127,"type":"integer"},{"type":"null"}]},"small":{"type":"integer"}}` + "`" + `
 if string(raw)!=want{t.Fatalf("advertised bounds: got %s want %s",raw,want)}
 registry,err:=tool.NewRegistry([]tool.Tool{Open{}});if err!=nil{t.Fatal(err)}
 for _,tc:=range []struct { arguments string; advertised, decodable bool }{
  {"{\"small\":0,\"nullable\":null}",true,true},
  {"{\"small\":0,\"nullable\":null,\"limit\":1}",true,true},
  {"{\"small\":0,\"nullable\":null,\"limit\":0}",false,false},
  {"{\"small\":0,\"nullable\":null,\"limit\":9223372036854775808}",true,false},
  {"{\"small\":300,\"nullable\":null}",true,false},
  {"{\"small\":-300,\"nullable\":null}",true,false},
  {"{\"small\":0,\"nullable\":-300}",true,false},
  {"{\"small\":0,\"nullable\":128}",false,false},
 }{
  call:=model.NewToolCall(model.ToolCallInput{Name:"open",Arguments:json.RawMessage(tc.arguments)})
  if err:=registry.ValidateCall(call);(err==nil)!=tc.advertised{t.Fatalf("schema validation of %s: %v",tc.arguments,err)}
  if _,err:=registry.Invoke(tool.Context{Context:t.Context()},call);(err==nil)!=tc.decodable{t.Fatalf("invocation of %s: %v",tc.arguments,err)}
 }
}
`
	dir := fixture(t, map[string]string{"tool.go": source, "tool_test.go": runtime})
	requireGenerate(t, dir, "./...")
	testFixture(t, dir)
	requireGenerate(t, dir, "-check", "./...")
}
