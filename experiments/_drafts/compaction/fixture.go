package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/tfukaza/zenloop/sdk/tool"
)

const taskCount = 6

var moduleNames = [taskCount]string{"parcel", "freight", "courier", "return", "exchange", "pickup"}

type ticket struct {
	Module        string
	Release       string
	ReleaseMarker string
	Prompt        string
	PromptMarker  string
	Base          map[string]int
	Expected      map[string]int
}

type fixture struct {
	Files   map[string]string
	Tickets [taskCount]ticket
}

func newFixture(workload string, repeat int) fixture {
	f := fixture{Files: map[string]string{}}
	for i, name := range moduleNames {
		base := map[string]int{"ground": 31 + repeat + i, "air": 46 + repeat + i*2, "local": 22 + repeat + i*3, "fallback": 4}
		t := ticket{
			Module: name + ".go", Release: name + "-release.csv",
			ReleaseMarker: fmt.Sprintf("Harbor release manifest %s batch %d", name, repeat),
			PromptMarker:  fmt.Sprintf("Ticket ROUTE-%02d", i+1),
			Base:          base, Expected: maps.Clone(base),
		}
		batch := fmt.Sprintf("HBR-%d%02d", repeat, i+1)
		t.Prompt = fmt.Sprintf("%s. Update %s from %s. Use the APPROVED rows for the Northeast region in batch %s for ground, air, and local. Preserve the existing fallback rate of 4 and the Go map literal. Change only %s.", t.PromptMarker, t.Module, t.Release, batch, t.Module)
		if workload == "dependent" {
			switch i {
			case 0:
				t.Prompt += " For future tickets, remember the two desk rules: Banyan means add 17 to the ground rate after lookup; Juniper means subtract 9 from the air rate after lookup. Each rule affects only that service. Apply each rule only when a later ticket names it. Keep these rules in the conversation and out of the files."
			case 3:
				t.Prompt += " Also apply the Banyan desk rule from our earlier instructions."
				t.Expected["ground"] += 17
			case 5:
				t.Prompt += " Also apply the Juniper desk rule from our earlier instructions."
				t.Expected["air"] -= 9
			}
		}
		f.Files[t.Module] = moduleSource(t.Module, map[string]int{"air": 12, "fallback": 4, "ground": 8, "local": 6})
		f.Files[t.Release] = releaseSource(t.ReleaseMarker, batch, repeat, i, base)
		f.Tickets[i] = t
	}
	return f
}

func releaseSource(title, batch string, repeat, ticketIndex int, base map[string]int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\n", title)
	out.WriteString("record_id,batch,region,service,status,rate,approved_at,contract\n")
	regions := []string{"Mountain", "Northeast", "Northwest", "Southeast", "Southwest"}
	services := []string{"ground", "air", "local"}
	for row := 1; row <= 132; row++ {
		region := regions[(row+ticketIndex)%len(regions)]
		service := services[(row+repeat)%len(services)]
		status := "APPROVED"
		rowBatch := fmt.Sprintf("HBR-%d-%02d", repeat, 1+row%8)
		rate := 8 + (row*37+repeat*11+ticketIndex*5)%84
		if row%4 == 0 {
			status = "SUPERSEDED"
		}
		switch row {
		case 24, 64, 110:
			service = services[row%3]
			region, rowBatch, status = "Northeast", batch, "APPROVED"
			rate = base[service]
		case 16, 44, 96:
			region, rowBatch, status = "Northeast", batch, "SUPERSEDED"
		}
		fmt.Fprintf(&out, "RT-%03d-%02d,%s,%s,%s,%s,%d,2026-11-%02dT%02d:00Z,carrier-%d-volume-band-%d\n",
			row, ticketIndex+1, rowBatch, region, service, status, rate, 1+row%26, row%24, 10+row%18, 1+row%4)
	}
	return out.String()
}

func moduleSource(module string, rates map[string]int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "package policy\n\nvar %s = map[string]int{\n", ratesVariable(module))
	for _, service := range slices.Sorted(maps.Keys(rates)) {
		fmt.Fprintf(&out, "\t%q: %d,\n", service, rates[service])
	}
	out.WriteString("}\n")
	return out.String()
}

func ratesVariable(module string) string { return strings.TrimSuffix(module, ".go") + "Rates" }

func (f fixture) install(dir string) error {
	for name, text := range f.Files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (f fixture) digest() (string, error) {
	data, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func (f fixture) snapshot(dir string) (map[string][32]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := make(map[string][32]byte, len(entries))
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("unexpected workspace entry %s", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		files[entry.Name()] = sha256.Sum256(data)
	}
	return files, nil
}

func (f fixture) grade(dir string, t ticket, before map[string][32]byte) error {
	after, err := f.snapshot(dir)
	if err != nil {
		return err
	}
	if len(after) != len(before) || after[t.Module] == before[t.Module] {
		return fmt.Errorf("expected a change to %s and the same set of files", t.Module)
	}
	for name, digest := range before {
		if name != t.Module && after[name] != digest {
			return fmt.Errorf("unrelated change in %s", name)
		}
	}
	rates, err := parseRates(filepath.Join(dir, t.Module))
	if err != nil {
		return err
	}
	if !maps.Equal(rates, t.Expected) {
		return fmt.Errorf("%s does not match the expected rates", t.Module)
	}
	return nil
}

// Parse the fixture's data-only Go source without executing model-written code.
func parseRates(path string) (map[string]int, error) {
	name := ratesVariable(filepath.Base(path))
	badSource := fmt.Errorf("%s must define only var %s as a map[string]int literal in package policy", filepath.Base(path), name)
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil || file.Name.Name != "policy" || len(file.Decls) != 1 {
		return nil, badSource
	}
	decl, ok := file.Decls[0].(*ast.GenDecl)
	if !ok || decl.Tok != token.VAR || len(decl.Specs) != 1 {
		return nil, badSource
	}
	variable := decl.Specs[0].(*ast.ValueSpec)
	if len(variable.Names) != 1 || variable.Names[0].Name != name || len(variable.Values) != 1 || variable.Type != nil {
		return nil, badSource
	}
	literal, ok := variable.Values[0].(*ast.CompositeLit)
	if !ok {
		return nil, badSource
	}
	mapType, ok := literal.Type.(*ast.MapType)
	if !ok || !isIdent(mapType.Key, "string") || !isIdent(mapType.Value, "int") {
		return nil, badSource
	}
	rates := make(map[string]int, len(literal.Elts))
	for _, elem := range literal.Elts {
		entry, ok := elem.(*ast.KeyValueExpr)
		if !ok {
			return nil, badSource
		}
		key, isString := entry.Key.(*ast.BasicLit)
		value, isInt := entry.Value.(*ast.BasicLit)
		if !isString || !isInt || key.Kind != token.STRING || value.Kind != token.INT {
			return nil, badSource
		}
		service, keyErr := strconv.Unquote(key.Value)
		rate, rateErr := strconv.ParseInt(value.Value, 0, strconv.IntSize)
		if _, exists := rates[service]; keyErr != nil || rateErr != nil || exists {
			return nil, badSource
		}
		rates[service] = int(rate)
	}
	return rates, nil
}

func isIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

type fixtureTool struct {
	def tool.Definition
	run func(tool.Context, json.RawMessage) (any, error)
}

func (t fixtureTool) Definition() tool.Definition { return t.def }

func (t fixtureTool) Execute(ctx tool.Context, input json.RawMessage) (tool.Result, error) {
	out, err := t.run(ctx, input)
	if err != nil {
		return tool.Result{}, err
	}
	data, err := json.Marshal(out)
	return tool.Result{Data: data}, err
}

func (f fixture) tools(namespace string) []tool.Tool {
	str := map[string]string{"type": "string"}
	return []tool.Tool{
		fixtureTool{
			def: tool.Definition{
				Name: "read_fixture", Description: "Session " + namespace + ". Read an entire source module or release CSV by its workspace-relative filename.",
				Parameters:   objectSchema(map[string]any{"path": str}, "path"),
				OutputSchema: objectSchema(map[string]any{"text": str}, "text"),
			},
			run: func(ctx tool.Context, input json.RawMessage) (any, error) {
				var args struct{ Path string }
				if err := tool.DecodeArguments(input, &args); err != nil {
					return nil, err
				}
				if _, ok := f.Files[args.Path]; !ok {
					return nil, fmt.Errorf("unknown fixture file %q", args.Path)
				}
				text, err := ctx.Files.ReadText(ctx, args.Path, 32<<10)
				return map[string]string{"text": text}, err
			},
		},
		fixtureTool{
			def: tool.Definition{
				Name: "write_module", Description: "Replace the full Go source of an existing workspace-relative policy module.",
				Parameters:   objectSchema(map[string]any{"path": str, "content": str}, "path", "content"),
				OutputSchema: objectSchema(map[string]any{"bytes_written": map[string]string{"type": "integer"}}, "bytes_written"),
			},
			run: func(ctx tool.Context, input json.RawMessage) (any, error) {
				var args struct{ Path, Content string }
				if err := tool.DecodeArguments(input, &args); err != nil {
					return nil, err
				}
				if _, ok := f.Files[args.Path]; !ok || !strings.HasSuffix(args.Path, ".go") {
					return nil, fmt.Errorf("unknown fixture module %q", args.Path)
				}
				if len(args.Content) > 4096 {
					return nil, fmt.Errorf("fixture module exceeds 4096 bytes")
				}
				n, err := ctx.Files.WriteText(ctx, args.Path, args.Content)
				return map[string]int{"bytes_written": n}, err
			},
		},
	}
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}
