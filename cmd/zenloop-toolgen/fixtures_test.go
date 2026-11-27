package main

const typedToolsFixture = `package fixture

import (
 "errors"
 "fmt"
 "github.com/tfukaza/zenloop/sdk/tool"
)

var ErrPartial = errors.New("partial result")

type CountMap map[string]int32
type Label = string

type Input struct {
 Value uint64 ` + "`json:\"value\"`" + `
 Signed int64 ` + "`json:\"signed\"`" + `
 Label *Label ` + "`json:\"label\"`" + `
 Flags []bool ` + "`json:\"flags\"`" + `
 Counts CountMap ` + "`json:\"counts\"`" + `
 Pair [2]string ` + "`json:\"pair\"`" + `
 Optional string ` + "`json:\"optional,omitempty\"`" + `
 NonNull *string ` + "`json:\"non_null,omitempty\" schema:\"nullable=false\"`" + `
 Fail bool ` + "`json:\"fail,omitempty\"`" + `
 Panic bool ` + "`json:\"panic,omitempty\"`" + `
}
type Output struct { Value uint64 ` + "`json:\"value\"`" + ` }

const MatrixName = "matrix"
const MatrixDescription = "Matrix echoes typed data while preserving exact integer values."

type Matrix struct{}
func (Matrix) Run(ctx tool.Context, input Input) (Output,error) {
 if input.Panic {panic("fixture panic")}
 if input.Fail {return Output{Value:input.Value},ErrPartial}
 return Output{Value:input.Value},ctx.Err()
}

const StatefulName = "stateful"
const StatefulDescription = "Stateful describes an operation using current agent metadata."

type Stateful struct { Prefix string; Configures *int; Describes *int; Retained *map[string]any }
func (s *Stateful) Run(ctx tool.Context,input struct{}) (Output,error) {return Output{Value:7},ctx.Err()}
func (s *Stateful) ConfigureDefinition(d *tool.Definition) {
 (*s.Configures)++
 d.Description=s.Prefix
 *s.Retained=d.Parameters
}
func (s *Stateful) Describe(ctx tool.DescriptionContext)(string,error) {
 (*s.Describes)++
 if err:=ctx.Err();err!=nil{return "",err}
 if ctx.Agent==nil{return "",fmt.Errorf("agent missing")}
 return s.Prefix+":"+ctx.Agent.Name,nil
}
`

const secondToolFixture = `package fixture
import "github.com/tfukaza/zenloop/sdk/tool"
type TextInput struct { Text string ` + "`json:\"text\"`" + ` }
type TextOutput struct { Text string ` + "`json:\"text\"`" + ` }
const ReverseName = "reverse"
const ReverseDescription = "Reverse returns a reversed string."

type Reverse struct{}
func (Reverse) Run(ctx tool.Context,input TextInput)(TextOutput,error) {
 runes:=[]rune(input.Text)
 for i,j:=0,len(runes)-1;i<j;i,j=i+1,j-1{runes[i],runes[j]=runes[j],runes[i]}
 return TextOutput{Text:string(runes)},ctx.Err()
}
`

const invalidSignatureFixture = `package fixture
const BrokenName = "broken"
const BrokenDescription = "Broken has an invalid tool signature."

type Broken struct{}
func (Broken) Run(string) string {return "bad"}
`

const externalToolFixture = `package fixture_test
import (
 "testing"
 "github.com/tfukaza/zenloop/sdk/tool"
 fixture "example.com/toolfixture"
)
const ExternalName = "external"
const ExternalDescription = "External uses an output declared in a different package."

type External struct{}
func (External) Run(ctx tool.Context,_ struct{})(fixture.Output,error){return fixture.Output{Value:9},ctx.Err()}
func TestExternalGeneratedTool(t *testing.T){
 var _ tool.Tool = External{}
 r,err:=tool.NewRegistry([]tool.Tool{External{}})
 if err!=nil{t.Fatal(err)}
 if names:=r.Names();len(names)!=1||names[0]!="external"{t.Fatal(names)}
}
`

const runtimeFixture = `package fixture
import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "strings"
 "testing"
 "github.com/tfukaza/zenloop/sdk/agentctx"
 "github.com/tfukaza/zenloop/sdk/model"
 "github.com/tfukaza/zenloop/sdk/tool"
)
const LocalOnlyName = "local_only"
const LocalOnlyDescription = "LocalOnly exists only in the ordinary test package."

type LocalOnly struct{}
func (LocalOnly) Run(ctx tool.Context,_ struct{})(Output,error){return Output{Value:11},ctx.Err()}

func TestSchemaAndExecution(t *testing.T){
 var _ tool.Tool=Matrix{}
 var _ tool.Tool=Reverse{}
 var _ tool.Tool=(*Stateful)(nil)
 var _ tool.Tool=LocalOnly{}
 registry,err:=tool.NewRegistry([]tool.Tool{Matrix{},Reverse{},LocalOnly{}})
 if err!=nil{t.Fatal(err)}
 const valid = ` + "`" + `{"value":18446744073709551615,"signed":-9223372036854775808,"label":null,"flags":null,"counts":null,"pair":["a","b"]}` + "`" + `
 invoke:=func(args string)(json.RawMessage,error){
  value,err:=registry.Invoke(tool.Context{Context:t.Context()},model.NewToolCall(model.ToolCallInput{Name:"matrix",Arguments:json.RawMessage(args)}));return value.Data,err
 }
 data,err:=invoke(valid)
 if err!=nil||string(data)!=` + "`" + `{"value":18446744073709551615}` + "`" + `{t.Fatalf("exact integer output %v %v",data,err)}
 for _,invalid:=range []string{
  strings.Replace(valid,"18446744073709551615","18446744073709551616",1),
  strings.Replace(valid,"-9223372036854775808","-9223372036854775809",1),
  strings.Replace(valid,` + "`" + `"value":18446744073709551615,` + "`" + `,"",1),
  strings.Replace(valid,` + "`" + `"pair":["a","b"]` + "`" + `,` + "`" + `"pair":["a"]` + "`" + `,1),
  strings.TrimSuffix(valid,"}")+",\"non_null\":null}",
  valid+" {}",
 }{
  if data,err:=invoke(invalid);err==nil{t.Fatalf("invalid input accepted: %v => %v",invalid,data)}
 }
 partial:=strings.TrimSuffix(valid,"}")+",\"fail\":true}"
 data,err=invoke(partial)
 if !errors.Is(err,ErrPartial)||string(data)!=` + "`" + `{"value":18446744073709551615}` + "`" + `{t.Fatalf("partial data lost %v %v",data,err)}
 panicking:=strings.TrimSuffix(valid,"}")+",\"panic\":true}"
 if data,err:=invoke(panicking);err==nil||len(data)!=0{t.Fatalf("panic escaped or data retained: %v %v",data,err)}
 ctx,cancel:=context.WithCancel(t.Context());cancel()
 _,err=registry.Invoke(tool.Context{Context:ctx},model.NewToolCall(model.ToolCallInput{Name:"matrix",Arguments:json.RawMessage(valid)}))
 if !errors.Is(err,context.Canceled){t.Fatalf("cancellation lost: %v",err)}
 definition:=Matrix{}.Definition()
 raw,err:=json.Marshal(definition.Parameters);if err!=nil{t.Fatal(err)}
 decoder:=json.NewDecoder(bytes.NewReader(raw));decoder.UseNumber()
 var schema map[string]any;if err:=decoder.Decode(&schema);err!=nil{t.Fatal(err)}
 props:=schema["properties"].(map[string]any)
 if props["value"].(map[string]any)["maximum"]!=json.Number("18446744073709551615")||props["signed"].(map[string]any)["minimum"]!=json.Number("-9223372036854775808"){t.Fatalf("integer schema rounded: %s",raw)}
 definition.Parameters["properties"].(map[string]any)["value"].(map[string]any)["maximum"]=0
 if data,err:=invoke(valid);err!=nil||len(data)==0{t.Fatalf("mutable definition corrupted registry: %v %v",data,err)}
 data[0]='['
 if data,err:=invoke(valid);err!=nil||data[0]!='{'{t.Fatalf("output alias retained: %v %v",data,err)}
}
func TestHookOwnershipAndDescription(t *testing.T){
 configured,described:=0,0
 var retained map[string]any
 state:=&Stateful{Prefix:"before",Configures:&configured,Describes:&described,Retained:&retained}
 first:=state.Definition()
 first.Parameters["mutated"]=true
 second:=state.Definition()
 if second.Parameters["mutated"]!=nil||configured!=2||described!=0{t.Fatalf("definition ownership/callback counts: %v %d %d",second,configured,described)}
 registry,err:=tool.NewRegistry([]tool.Tool{state});if err!=nil{t.Fatal(err)}
 if configured!=3||described!=0{t.Fatalf("registration callback counts %d %d",configured,described)}
 retained["type"]="string"
 state.Prefix="after"
 for range 2 {
  definitions,err:=registry.ResolveDefinitions(tool.DescriptionContext{Context:t.Context(),Agent:&agentctx.Agent{Name:"reviewer"}})
  if err!=nil||len(definitions)!=1||definitions[0].Description()!="after:reviewer"{t.Fatalf("dynamic receiver or context lost: %+v %v",definitions,err)}
 }
 if configured!=3||described!=2||registry.Definitions()[0].Description!="before"||registry.Definitions()[0].Parameters["type"]!="object"{t.Fatalf("registration snapshot changed: %d %d %+v",configured,described,registry.Definitions())}
}
`

const rawToolFixture = `package fixture
import (
 "encoding/json"
 "github.com/tfukaza/zenloop/sdk/tool"
)
const RawName = "raw"
const RawDescription = "Raw passes through object JSON."

type Raw struct{}
func (Raw) Run(ctx tool.Context,input json.RawMessage)(json.RawMessage,error){return input,ctx.Err()}
`

const rawRuntimeFixture = `package fixture
import (
 "encoding/json"
 "testing"
 "github.com/tfukaza/zenloop/sdk/model"
 "github.com/tfukaza/zenloop/sdk/tool"
)
func TestRawDefinitionSchema(t *testing.T){
 registry,err:=tool.NewRegistry([]tool.Tool{Raw{}});if err!=nil{t.Fatal(err)}
 for _,text:=range []string{` + "`" + `{"text":"ok"}` + "`" + `,` + "`" + `{"text":1}` + "`" + `}{
  data,err:=registry.Invoke(tool.Context{Context:t.Context()},model.NewToolCall(model.ToolCallInput{Name:"raw",Arguments:json.RawMessage(text)}))
  if text==` + "`" + `{"text":"ok"}` + "`" + ` {if err!=nil||string(data.Data)!=text{t.Fatalf("raw lost: %v %v",data,err)}} else if err==nil{t.Fatal("definition schema validation bypassed")}
 }
}
`
