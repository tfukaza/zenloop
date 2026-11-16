package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/tfukaza/zenloop/sdk/model"
)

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

// ValidateCall checks the registered tool name and validates the original JSON
// argument object against its frozen schema. It does not modify or coerce data.
// It is safe for concurrent calls after successful registry construction.
func (r *Registry) ValidateCall(call model.ToolCall) error {
	schema, ok := r.schemas[call.Name()]
	if !ok {
		return argumentError(call.Name(), "/", "unknown tool")
	}
	return validateArguments(call.Name(), json.RawMessage(call.Arguments().String()), schema)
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
				issues = append(issues, ArgumentValidationIssue{Path: instancePath(segments), Message: "required property is missing"})
			}
			return
		}
		issues = append(issues, ArgumentValidationIssue{Path: instancePath(e.InstanceLocation), Message: text})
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
