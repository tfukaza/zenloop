package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/constant"
	"go/format"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/tfukaza/zenloop/sdk/internal/toolschema"
	"golang.org/x/tools/go/packages"
)

func generate(patterns []string, check bool) error {
	units, err := discover(patterns)
	if err != nil {
		return err
	}
	overlay := map[string][]byte{}
	for _, u := range units {
		var b strings.Builder
		fmt.Fprintf(&b, "package %s\n", u.name)
		prefix := "tool."
		if u.sdk {
			prefix = ""
			if len(u.decls) > 0 {
				b.WriteString("import \"encoding/json\"\n")
			}
		} else if len(u.decls) > 0 {
			fmt.Fprintf(&b, "import tool %q\nimport \"encoding/json\"\n", toolPath)
		}
		for _, d := range u.decls {
			jsonType := "json.RawMessage"

			fmt.Fprintf(&b, "func (%s) Definition() %sDefinition {panic(\"stub\")}\nfunc (%s) Execute(%sContext,%s)(%s,error){panic(\"stub\")}\n", d.receiver, prefix, d.receiver, prefix, jsonType, prefix+"Result")
		}
		overlay[filepath.Join(u.dir, u.output)] = []byte(b.String())
	}
	ps, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps | packages.NeedTypesSizes | packages.NeedForTest, Tests: true, Overlay: overlay}, patterns...)
	if err != nil {
		return err
	}
	// Include loaded dependencies so a selected host can bootstrap local tool packages.
	loaded := map[string]*packages.Package{}
	var collect func(*packages.Package)
	collect = func(p *packages.Package) {
		if _, ok := loaded[p.ID]; ok {
			return
		}
		loaded[p.ID] = p
		for _, dependency := range p.Imports {
			collect(dependency)
		}
	}
	for _, p := range ps {
		collect(p)
	}
	ps = nil
	for _, p := range loaded {
		ps = append(ps, p)
	}
	for _, p := range ps {
		if len(p.Errors) > 0 {
			return fmt.Errorf("%s", p.Errors[0])
		}
	}
	outputs := map[string][]byte{}
	for _, u := range units {
		if len(u.decls) == 0 {
			path := filepath.Join(u.dir, u.output)
			if old, e := os.ReadFile(path); e == nil && bytes.HasPrefix(old, []byte(marker)) {
				outputs[path] = nil
			}
			continue
		}
		var pkg *packages.Package
		outputPath := filepath.Join(u.dir, u.output)
		test := strings.HasSuffix(u.output, "_test.go")
		for _, p := range ps {
			if p.Name == u.name && (p.ForTest != "") == test && slices.Contains(p.GoFiles, outputPath) {
				pkg = p
				break
			}
		}
		if pkg == nil || pkg.Types == nil {
			return fmt.Errorf("cannot load tool package %s", u.dir)
		}
		var body strings.Builder
		needsFmt := false
		qualifier := func(p *types.Package) string {
			if p == pkg.Types {
				return ""
			}
			return p.Name()
		}
		imports := map[string]string{toolPath: "tool", "encoding/json": "json", "fmt": "fmt"}
		for _, d := range u.decls {
			for _, suffix := range []string{"Name", "Description"} {
				value, ok := pkg.Types.Scope().Lookup(d.name + suffix).(*types.Const)
				if !ok || value.Val().Kind() != constant.String {
					return fmt.Errorf("%s: %s%s must be a string constant", d.file, d.name, suffix)
				}
				metadataFile := pkg.Fset.Position(value.Pos()).Filename
				metadataSource, err := os.ReadFile(metadataFile)
				if err != nil {
					return err
				}
				if buildDependent(metadataFile, metadataSource) {
					return fmt.Errorf("%s: tool metadata must be build-independent", metadataFile)
				}
				text := constant.StringVal(value.Val())
				if suffix == "Name" {
					d.wire = text
				} else {
					d.description = text
				}
			}
			if strings.TrimSpace(d.description) == "" || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`).MatchString(d.wire) {
				return fmt.Errorf("%s: invalid name or empty description", d.file)
			}
			obj := pkg.Types.Scope().Lookup(d.name)
			if obj == nil {
				return fmt.Errorf("%s: missing type %s", d.file, d.name)
			}
			recv := obj.Type()
			if strings.HasPrefix(d.receiver, "*") {
				recv = types.NewPointer(recv)
			}
			method, _, _ := types.LookupFieldOrMethod(recv, false, pkg.Types, "Run")
			if method == nil {
				return fmt.Errorf("%s: %s requires Run", d.file, d.name)
			}
			sig, ok := method.Type().(*types.Signature)
			if !ok || sig.Variadic() || sig.Params().Len() != 2 || sig.Results().Len() != 2 || types.TypeString(types.Unalias(sig.Params().At(0).Type()), nil) != toolPath+".Context" || !types.Identical(sig.Results().At(1).Type(), types.Universe.Lookup("error").Type()) {
				return fmt.Errorf("%s: invalid Run signature for %s", d.file, d.name)
			}
			d.input = sig.Params().At(1).Type()
			d.output = sig.Results().At(0).Type()
			for _, h := range []string{"ConfigureDefinition", "Describe"} {
				m, _, _ := types.LookupFieldOrMethod(recv, false, pkg.Types, h)
				if m == nil {
					if !strings.HasPrefix(d.receiver, "*") {
						if pointerMethod, _, _ := types.LookupFieldOrMethod(types.NewPointer(recv), false, pkg.Types, h); pointerMethod != nil {
							return fmt.Errorf("%s: %s is only available on pointer receiver", d.file, h)
						}
					}
					continue
				}
				hs := m.Type().(*types.Signature)
				valid := !hs.Variadic() && hs.Params().Len() == 1
				if h == "ConfigureDefinition" {
					valid = valid && hs.Results().Len() == 0 && types.TypeString(types.Unalias(hs.Params().At(0).Type()), nil) == "*"+toolPath+".Definition"
					d.configure = true
				} else {
					valid = valid && hs.Results().Len() == 2 && types.TypeString(types.Unalias(hs.Params().At(0).Type()), nil) == toolPath+".DescriptionContext" && types.Identical(hs.Results().At(0).Type(), types.Typ[types.String]) && types.Identical(hs.Results().At(1).Type(), types.Universe.Lookup("error").Type())
					d.describe = true
				}
				if !valid {
					return fmt.Errorf("%s: invalid %s signature", d.file, h)
				}
			}
			in, err := rootSchema(d.input, d, pkg.TypesSizes)
			if err != nil {
				return fmt.Errorf("%s: %s input: %w", d.file, d.name, err)
			}
			out, err := rootSchema(d.output, d, pkg.TypesSizes)
			if err != nil {
				return fmt.Errorf("%s: %s output: %w", d.file, d.name, err)
			}
			for _, s := range []map[string]any{in, out} {
				rawSchema, marshalErr := json.Marshal(s)
				if marshalErr != nil {
					return marshalErr
				}
				var normalized map[string]any
				decoder := json.NewDecoder(bytes.NewReader(rawSchema))
				decoder.UseNumber()
				if err := decoder.Decode(&normalized); err != nil {
					return err
				}
				if _, err := toolschema.Compile(d.wire, normalized); err != nil {
					return fmt.Errorf("%s: %w", d.file, err)
				}
			}
			q := func(p *types.Package) string {
				if p == pkg.Types {
					return ""
				}
				if alias, ok := imports[p.Path()]; ok {
					return alias
				}
				alias := qualifier(p)
				base := alias
				for index := 2; ; index++ {
					used := false
					for _, existing := range imports {
						if existing == alias {
							used = true
							break
						}
					}
					if !used {
						break
					}
					alias = fmt.Sprintf("%s%d", base, index)
				}
				imports[p.Path()] = alias
				return alias
			}
			input := types.TypeString(d.input, q)
			fmt.Fprintf(&body, "var _ tool.Tool = (*%s)(nil)\n", d.name)
			fmt.Fprintf(&body, "func (t %s) Definition() tool.Definition { d := tool.Definition{Name:%q,Description:%q,Parameters:%s,OutputSchema:%s};", d.receiver, d.wire, d.description, literal(in), literal(out))
			if d.configure {
				body.WriteString("t.ConfigureDefinition(&d);")
			}
			if d.describe {
				body.WriteString("d.DescriptionCallback=t.Describe;")
			}
			body.WriteString("return d }\n")
			fmt.Fprintf(&body, "func (t %s) Execute(ctx tool.Context, raw json.RawMessage)(tool.Result,error){", d.receiver)
			if isRaw(d.input) {
				body.WriteString("input := raw;")
			} else {
				fmt.Fprintf(&body, "var input %s; if err:=tool.DecodeArguments(raw,&input);err!=nil{return tool.Result{},err};", input)
			}
			body.WriteString("output,err:=t.Run(ctx,input);")
			if isResult(d.output) {
				body.WriteString("return output,err }\n")
			} else if isRaw(d.output) {
				body.WriteString("return tool.Result{Data:output},err }\n")
			} else {
				body.WriteString("data,encodeErr:=json.Marshal(output);if encodeErr!=nil{return tool.Result{},fmt.Errorf(\"cannot encode tool result\")};if string(data)==\"null\"&&err!=nil{return tool.Result{},err};return tool.Result{Data:data},err }\n")
				needsFmt = true
			}

		}
		if !needsFmt {
			delete(imports, "fmt")
		}
		var source strings.Builder
		fmt.Fprintf(&source, "%s\n\npackage %s\n\nimport (\n", marker, u.name)
		paths := make([]string, 0, len(imports))
		for path := range imports {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			fmt.Fprintf(&source, "%s %q\n", imports[path], path)
		}
		source.WriteString(")\n")
		source.WriteString(body.String())
		code := source.String()
		if pkg.Types.Path() == toolPath {
			code = strings.ReplaceAll(code, "tool.", "")
			code = strings.ReplaceAll(code, "tool \""+toolPath+"\"\n", "")
		}
		formatted, err := format.Source([]byte(code))
		if err != nil {
			return fmt.Errorf("format %s: %w", u.dir, err)
		}
		outputs[filepath.Join(u.dir, u.output)] = formatted
	}
	for path, data := range outputs {
		if data == nil {
			for _, u := range units {
				if filepath.Join(u.dir, u.output) == path {
					overlay[path] = []byte("package " + u.name + "\n")
					break
				}
			}
		} else {
			overlay[path] = data
		}
	}
	rendered, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedImports | packages.NeedDeps, Tests: true, Overlay: overlay}, patterns...)
	if err != nil {
		return err
	}
	checked := map[string]bool{}
	var checkPackage func(*packages.Package) error
	checkPackage = func(p *packages.Package) error {
		if checked[p.ID] {
			return nil
		}
		checked[p.ID] = true
		if len(p.Errors) > 0 {
			return fmt.Errorf("%s", p.Errors[0])
		}
		for _, dependency := range p.Imports {
			if err := checkPackage(dependency); err != nil {
				return err
			}
		}
		return nil
	}
	for _, p := range rendered {
		if err := checkPackage(p); err != nil {
			return err
		}
	}
	paths := make([]string, 0, len(outputs))
	for p := range outputs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		old, e := os.ReadFile(p)
		if e == nil && !bytes.HasPrefix(old, []byte(marker)) {
			return fmt.Errorf("refusing to overwrite %s", p)
		}
		if check && !bytes.Equal(old, outputs[p]) {
			return fmt.Errorf("generated file is stale: %s", p)
		}
	}
	if check {
		return nil
	}
	for _, p := range paths {
		data := outputs[p]
		if data == nil {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		old, _ := os.ReadFile(p)
		if bytes.Equal(old, data) {
			continue
		}
		f, err := os.CreateTemp(filepath.Dir(p), ".toolgen-*")
		if err != nil {
			return err
		}
		name := f.Name()
		_, err = f.Write(data)
		if err == nil {
			err = f.Close()
		} else {
			f.Close()
		}
		if err == nil {
			err = os.Chmod(name, 0644)
		}
		if err == nil {
			err = os.Rename(name, p)
		}
		os.Remove(name)
		if err != nil {
			return err
		}
	}
	return nil
}

func isRaw(t types.Type) bool {
	return types.TypeString(t, nil) == "encoding/json.RawMessage" || types.TypeString(types.Unalias(t), nil) == "encoding/json.RawMessage" || types.TypeString(types.Unalias(t), nil) == "encoding/json/jsontext.Value"
}
func literal(v any) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("map[string]any{")
		for _, k := range keys {
			fmt.Fprintf(&b, "%q:%s,", k, literal(x[k]))
		}
		b.WriteString("}")
		return b.String()
	case []any:
		var b strings.Builder
		b.WriteString("[]any{")
		for _, v := range x {
			b.WriteString(literal(v) + ",")
		}
		b.WriteString("}")
		return b.String()
	case []string:
		a := make([]any, len(x))
		for i, v := range x {
			a[i] = v
		}
		return literal(a)
	case string:
		return strconv.Quote(x)
	case json.Number:
		return "json.Number(" + strconv.Quote(string(x)) + ")"
	case int64:
		return fmt.Sprintf("int64(%d)", x)
	case uint64:
		return fmt.Sprintf("uint64(%d)", x)
	default:
		return fmt.Sprintf("%#v", x)
	}
}
