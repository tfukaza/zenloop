package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

var conditionalSuffix = regexp.MustCompile(`_(aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows|386|amd64|arm|arm64|loong64|mips|mipsle|mips64|mips64le|ppc64|ppc64le|riscv64|s390x|wasm)\.go$`)

func buildDependent(path string, source []byte) bool {
	base := strings.TrimSuffix(filepath.Base(path), ".go")
	if conditionalSuffix.MatchString(strings.TrimSuffix(base, "_test") + ".go") {
		return true
	}
	var header scanner.Scanner
	header.Init(token.NewFileSet().AddFile(path, -1, len(source)), source, nil, scanner.ScanComments)
	for {
		_, tok, comment := header.Scan()
		if tok != token.COMMENT {
			return false
		}
		if constraint.IsGoBuild(comment) || constraint.IsPlusBuild(comment) {
			return true
		}
	}
}

func discover(patterns []string) ([]*unit, error) {
	ps, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedDeps | packages.NeedModule, Tests: true}, patterns...)
	if err != nil {
		return nil, err
	}
	dirs := map[string]string{}
	visited := map[string]bool{}
	var visit func(*packages.Package)
	visit = func(p *packages.Package) {
		if visited[p.ID] {
			return
		}
		visited[p.ID] = true
		for _, f := range p.GoFiles {
			dirs[filepath.Dir(f)] = strings.Fields(p.PkgPath)[0]
		}
		for _, p := range p.Imports {
			if p.Module != nil && p.Module.Main {
				visit(p)
			}
		}
	}
	for _, p := range ps {
		visit(p)
	}
	var result []*unit
	for dir, pkgPath := range dirs {
		units, err := discoverDirectory(dir, pkgPath)
		if err != nil {
			return nil, err
		}
		result = append(result, units...)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].dir+result[i].output < result[j].dir+result[j].output })
	return result, nil
}

type sourceFile struct {
	path              string
	syntax            *ast.File
	test, conditional bool
}

func discoverDirectory(dir, pkgPath string) ([]*unit, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	units := map[string]*unit{}
	var files []sourceFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		path := filepath.Join(dir, name)
		source, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		generated := bytes.HasPrefix(source, []byte(marker))
		mode := parser.Mode(0)
		if generated {
			if name != "zz_tools_gen.go" && name != "zz_tools_gen_test.go" && name != "zz_tools_external_gen_test.go" {
				continue
			}
			mode = parser.PackageClauseOnly
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, source, mode)
		if err != nil {
			return nil, err
		}
		output := "zz_tools_gen.go"
		test := strings.HasSuffix(name, "_test.go")
		if generated {
			output = name
		} else {
			if test {
				output = "zz_tools_gen_test.go"
				if strings.HasSuffix(f.Name.Name, "_test") {
					output = "zz_tools_external_gen_test.go"
				}
			}
			files = append(files, sourceFile{path: path, syntax: f, test: test, conditional: buildDependent(path, source)})
		}
		if units[output] == nil {
			units[output] = &unit{dir: dir, name: f.Name.Name, output: output, sdk: pkgPath == toolPath && f.Name.Name == "tool"}
		}
	}
	var result []*unit
	for _, u := range units {
		if err := u.findDeclarations(files); err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	return result, nil
}

func (u *unit) findDeclarations(files []sourceFile) error {
	test := strings.HasSuffix(u.output, "_test.go")
	names := map[string]bool{}
	methods := map[string][]receiverMethod{}
	var candidates []sourceFile
	for _, file := range files {
		if file.syntax.Name.Name != u.name || file.test && !test {
			continue
		}
		for name := range file.syntax.Scope.Objects {
			names[name] = true
		}
		if file.test == test {
			candidates = append(candidates, file)
		}
		for _, node := range file.syntax.Decls {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			switch fn.Name.Name {
			case "Run", "Describe", "ConfigureDefinition", "Definition", "Execute":
				r := fn.Recv.List[0].Type
				ptr, pointer := r.(*ast.StarExpr)
				if pointer {
					r = ptr.X
				}
				if id, ok := r.(*ast.Ident); ok {
					methods[id.Name] = append(methods[id.Name], receiverMethod{name: fn.Name.Name, path: file.path, pointer: pointer, conditional: file.conditional})
				}
			}
		}
	}

	for _, file := range candidates {
		for _, node := range file.syntax.Decls {
			g, ok := node.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, spec := range g.Specs {
				t := spec.(*ast.TypeSpec)
				name := t.Name.Name
				if !names[name+"Name"] && !names[name+"Description"] {
					continue
				}
				if _, ok := t.Type.(*ast.StructType); !ok || t.TypeParams != nil {
					return fmt.Errorf("%s: tool must be a nongeneric struct", file.path)
				}
				if file.conditional {
					return fmt.Errorf("%s: tools must be build-independent", file.path)
				}
				d := &declaration{name: name, file: file.path, receiver: name}
				for _, method := range methods[name] {
					if method.name == "Definition" || method.name == "Execute" {
						return fmt.Errorf("%s: handwritten %s conflicts with generated method", method.path, method.name)
					}
					if method.conditional {
						return fmt.Errorf("%s: tool method %s must be build-independent", method.path, method.name)
					}
					if method.name == "Run" && method.pointer {
						d.receiver = "*" + name
					}
				}
				u.decls = append(u.decls, d)
			}
		}
	}
	sort.Slice(u.decls, func(i, j int) bool { return u.decls[i].name < u.decls[j].name })
	return nil
}

type receiverMethod struct {
	name, path           string
	pointer, conditional bool
}
