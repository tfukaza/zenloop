// Package toolschema shares tool schema compilation between generation and registration.
package toolschema

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type schemaLoader struct{}

func (schemaLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema resource %q is not supported", url)
}

// Compile validates a tool schema and all document-local references without external loading.
func Compile(name string, document map[string]any) (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	compiler.UseLoader(schemaLoader{})
	location := "https://zenloop.invalid/tools/" + name
	if err := compiler.AddResource(location, document); err != nil {
		return nil, err
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		return nil, err
	}
	if err := compileReferences(compiler, location, document, nil); err != nil {
		return nil, err
	}
	return schema, nil
}

// ValidateCall checks the registered tool name and validates the original JSON
// argument object against its frozen schema. It does not modify or coerce data.
// It is safe for concurrent calls after successful registry construction.
func instancePath(segments []string) string {
	if len(segments) == 0 {
		return "/"
	}
	escaped := make([]string, len(segments))
	for i, segment := range segments {
		escaped[i] = strings.ReplaceAll(strings.ReplaceAll(segment, "~", "~0"), "/", "~1")
	}
	return "/" + strings.Join(escaped, "/")
}

// compileReferences checks references even in unused definitions. It visits only
// schema-bearing keywords, leaving example/default objects as ordinary data.
func compileReferences(compiler *jsonschema.Compiler, location string, value any, path []string) error {
	schema, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	pointer := ""
	if len(path) > 0 {
		pointer = instancePath(path)
	}
	compiled, err := compiler.Compile(location + "#" + url.PathEscape(pointer))
	if err != nil {
		return err
	}
	draft := compiled.DraftVersion
	if draft < 2019 && compiled.Ref != nil {
		return nil
	}
	visit := func(value any, segments ...string) error {
		childPath := append(append([]string(nil), path...), segments...)
		return compileReferences(compiler, location, value, childPath)
	}
	mapKeywords := []string{"definitions", "properties", "patternProperties", "dependencies"}
	if draft >= 2019 {
		mapKeywords = append(mapKeywords, "$defs", "dependentSchemas")
	}
	for _, keyword := range mapKeywords {
		if children, ok := schema[keyword].(map[string]any); ok {
			keys := make([]string, 0, len(children))
			for key := range children {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if err := visit(children[key], keyword, key); err != nil {
					return err
				}
			}
		}
	}
	arrayKeywords := []string{"allOf", "anyOf", "oneOf"}
	if draft >= 2020 {
		arrayKeywords = append(arrayKeywords, "prefixItems")
	}
	for _, keyword := range arrayKeywords {
		if children, ok := schema[keyword].([]any); ok {
			for i, child := range children {
				if err := visit(child, keyword, fmt.Sprint(i)); err != nil {
					return err
				}
			}
		}
	}
	singleKeywords := []string{"items", "additionalProperties", "not"}
	if draft < 2020 {
		if _, ok := schema["items"].([]any); ok {
			singleKeywords = append(singleKeywords, "additionalItems")
		}
	}
	if draft >= 6 {
		singleKeywords = append(singleKeywords, "contains", "propertyNames")
	}
	if draft >= 7 {
		singleKeywords = append(singleKeywords, "if", "then", "else")
	}
	if draft >= 2019 {
		singleKeywords = append(singleKeywords, "unevaluatedItems", "unevaluatedProperties", "contentSchema")
	}
	for _, keyword := range singleKeywords {
		if keyword == "items" {
			if children, ok := schema[keyword].([]any); ok {
				for i, child := range children {
					if err := visit(child, keyword, fmt.Sprint(i)); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := visit(schema[keyword], keyword); err != nil {
			return err
		}
	}
	return nil
}
