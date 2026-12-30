package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/tfukaza/zenloop/sdk/internal/toolschema"
)

// DecodeArguments decodes exactly one JSON object, rejecting unknown fields.
func DecodeArguments(args json.RawMessage, dst any) error {
	object := bytes.TrimLeft(args, " \t\r\n")
	if len(object) == 0 || object[0] != '{' {
		return fmt.Errorf("arguments must be a valid JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if len(bytes.Trim(args[d.InputOffset():], " \t\r\n")) != 0 {
		return fmt.Errorf("arguments must contain exactly one JSON object")
	}
	return nil
}

// Schema derives an independently owned object schema from a Go type.
func Schema[T any]() (map[string]any, error) {
	return toolschema.Derive(reflect.TypeFor[T]())
}

// ArgumentValidationIssue identifies an invalid argument using a JSON Pointer.
// Path is "/" for errors concerning the complete argument object.
type ArgumentValidationIssue struct {
	Path    string
	Message string
}

// ArgumentValidationError reports failures against a registered tool's schema.
// Issues are sorted by path and message; they contain no validator-specific types.
type ArgumentValidationError struct {
	ToolName string
	Issues   []ArgumentValidationIssue
}

func (e *ArgumentValidationError) Error() string {
	var parts []string
	for _, issue := range e.Issues {
		parts = append(parts, issue.Path+": "+issue.Message)
	}
	return fmt.Sprintf("invalid arguments for tool %q: %s", e.ToolName, strings.Join(parts, "; "))
}

func argumentError(name, path, message string) error {
	return &ArgumentValidationError{ToolName: name, Issues: []ArgumentValidationIssue{{Path: path, Message: message}}}
}

func validateArguments(name string, arguments json.RawMessage, schema *jsonschema.Schema) error {
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	var instance map[string]any
	if err := decoder.Decode(&instance); err != nil {
		return argumentError(name, "/", "arguments must be a valid JSON object: "+err.Error())
	}
	if instance == nil {
		return argumentError(name, "/", "arguments must be a valid JSON object")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return argumentError(name, "/", "arguments must contain exactly one JSON object")
	}
	if err := schema.Validate(instance); err != nil {
		var validation *jsonschema.ValidationError
		if !errors.As(err, &validation) {
			return argumentError(name, "/", err.Error())
		}
		issues := validationIssues(validation)
		return &ArgumentValidationError{ToolName: name, Issues: issues}
	}
	return nil
}

func validationIssues(validation *jsonschema.ValidationError) []ArgumentValidationIssue {
	var issues []ArgumentValidationIssue
	var visit func(*jsonschema.ValidationError)
	visit = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, cause := range e.Causes {
				visit(cause)
			}
			return
		}
		output := e.DetailedOutput()
		text := output.Error.String()
		if required, ok := e.ErrorKind.(*kind.Required); ok {
			for _, missing := range required.Missing {
				segments := append(append([]string(nil), e.InstanceLocation...), missing)
				issues = append(issues, ArgumentValidationIssue{Path: toolschema.Pointer(segments), Message: "required property is missing"})
			}
			return
		}
		path := toolschema.Pointer(e.InstanceLocation)
		if path == "" {
			path = "/"
		}
		issues = append(issues, ArgumentValidationIssue{Path: path, Message: text})
	}
	visit(validation)
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Path == issues[j].Path {
			return issues[i].Message < issues[j].Message
		}
		return issues[i].Path < issues[j].Path
	})
	return issues
}
