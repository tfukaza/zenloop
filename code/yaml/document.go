package yaml

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tfukaza/zenloop/code/api"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk/workflow"
	yamlv3 "go.yaml.in/yaml/v3"
)

// Definition kinds, as written in a document's kind field and reported in
// api.Definition.
const (
	kindAgent    = "Agent"
	kindTeam     = "Team"
	kindWorkflow = "Workflow"
)

// definitionVersion is the only definition document version this reader accepts.
const definitionVersion = 1

// maxDefinitionBytes bounds one definition file; maxFrontmatterBytes bounds the
// YAML frontmatter of a Markdown agent.
const (
	maxDefinitionBytes  = 1 << 20
	maxFrontmatterBytes = 64 << 10
)

var errNotMapping = errors.New("document must be a YAML mapping")

// definitionDirectories holds the directory scanned for each kind's named definitions.
var definitionDirectories = map[string]string{
	kindAgent:    subagentDirectory,
	kindTeam:     ".zenloop/team",
	kindWorkflow: ".zenloop/workflows",
}

// header is the envelope shared by YAML definition documents. Markdown agents
// and the root configuration have none.
type header struct {
	Version int    `yaml:"version"`
	Kind    string `yaml:"kind"`
}

func (h header) check(kind string) error {
	if h.Version != definitionVersion || h.Kind != kind {
		return fmt.Errorf("%s definition requires version: %d and kind: %s", kind, definitionVersion, kind)
	}
	return nil
}

type agentDocument struct {
	Header header                        `yaml:",inline"`
	Agent  agentrecipe.AgentConfigUpdate `yaml:",inline"`
}

type teamDocument struct {
	Header header        `yaml:",inline"`
	Team   workflow.Team `yaml:",inline"`
}

type workflowDocument struct {
	Header   header            `yaml:",inline"`
	Workflow workflow.Workflow `yaml:",inline"`
}

// parseDefinition parses one definition file. A .md file is a Markdown agent;
// any other file is a YAML document that declares its kind.
func parseDefinition(text, ext string) (*definitionFile, error) {
	if ext == ".md" {
		return parseMarkdownAgent(text)
	}
	mapping, err := parseMapping(text, true)
	if err != nil {
		return nil, err
	}
	switch kind := declaredKind(mapping); kind {
	case kindAgent:
		return parseAgentDocument(text, mapping)
	case kindTeam:
		return parseTeamDocument(text, mapping)
	case kindWorkflow:
		return parseWorkflowDocument(text, mapping)
	default:
		return nil, fmt.Errorf("unknown definition kind %q", kind)
	}
}

// declaredKind returns the text of the mapping's kind entry, or "" without
// one. It does not follow an alias; an aliased kind yields its anchor name.
func declaredKind(mapping *yamlv3.Node) string {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "kind" {
			return mapping.Content[i+1].Value
		}
	}
	return ""
}

// parseAgentDocument decodes a YAML agent. Agents reject null values; team and
// workflow documents accept them.
func parseAgentDocument(text string, mapping *yamlv3.Node) (*definitionFile, error) {
	if err := checkNode(mapping, map[*yamlv3.Node]bool{}, false); err != nil {
		return nil, err
	}
	var document agentDocument
	if err := decodeStrict(text, &document); err != nil {
		return nil, err
	}
	if err := document.Header.check(kindAgent); err != nil {
		return nil, err
	}
	if document.Agent.Name == nil || strings.TrimSpace(*document.Agent.Name) == "" {
		return nil, fmt.Errorf("%s definition requires a name", kindAgent)
	}
	return agentDefinition(document.Agent), nil
}

func parseTeamDocument(text string, mapping *yamlv3.Node) (*definitionFile, error) {
	var document teamDocument
	if err := decodeNullable(text, mapping, &document); err != nil {
		return nil, err
	}
	team := document.Team
	if err := checkNamedHeader(document.Header, kindTeam, team.Name); err != nil {
		return nil, err
	}
	return &definitionFile{Definition: api.Definition{Kind: kindTeam, Name: team.Name, Description: team.Description}, team: &team}, nil
}

func parseWorkflowDocument(text string, mapping *yamlv3.Node) (*definitionFile, error) {
	var document workflowDocument
	if err := decodeNullable(text, mapping, &document); err != nil {
		return nil, err
	}
	flow := document.Workflow
	if err := checkNamedHeader(document.Header, kindWorkflow, flow.Name); err != nil {
		return nil, err
	}
	return &definitionFile{Definition: api.Definition{Kind: kindWorkflow, Name: flow.Name, Description: flow.Description}, flow: &flow}, nil
}

// decodeNullable decodes a team or workflow document, whose values may be
// null. The document itself may not be: yaml.v3 panics when it fills inline
// fields from a mapping tagged null.
func decodeNullable(text string, mapping *yamlv3.Node, out any) error {
	if mapping.ShortTag() == "!!null" {
		return errNotMapping
	}
	return decodeStrict(text, out)
}

// checkNamedHeader checks a team or workflow header. Their names key the
// catalog and form agent names, so they follow the workflow identifier rule.
func checkNamedHeader(h header, kind, name string) error {
	if err := h.check(kind); err != nil {
		return err
	}
	if !workflow.ValidName(name) {
		return fmt.Errorf("invalid %s name %q", kind, name)
	}
	return nil
}

// agentDefinition describes a parsed agent, whose name the parser has checked.
func agentDefinition(agent agentrecipe.AgentConfigUpdate) *definitionFile {
	file := &definitionFile{Definition: api.Definition{Kind: kindAgent, Name: *agent.Name}, agent: &agent}
	if agent.Description != nil {
		file.Description = *agent.Description
	}
	return file
}

// parseMarkdownAgent reads YAML frontmatter and a Markdown prompt body. An
// absent or whitespace-only body leaves SystemPrompt unset, so the agent
// inherits the baseline prompt.
func parseMarkdownAgent(text string) (*definitionFile, error) {
	frontmatter, body, err := splitFrontmatter(text)
	if err != nil {
		return nil, err
	}
	var agent agentrecipe.AgentConfigUpdate
	if err := decodeDocument(frontmatter, &agent); err != nil {
		return nil, err
	}
	if agent.SystemPrompt != nil {
		return nil, fmt.Errorf("agent frontmatter cannot contain system_prompt; use the Markdown body")
	}
	if agent.Name == nil || strings.TrimSpace(*agent.Name) == "" {
		return nil, fmt.Errorf("agent frontmatter requires a nonblank name")
	}
	if agent.Description == nil || strings.TrimSpace(*agent.Description) == "" {
		return nil, fmt.Errorf("agent frontmatter requires a nonblank description")
	}
	if strings.TrimSpace(body) != "" {
		agent.SystemPrompt = &body
	}
	return agentDefinition(agent), nil
}

// splitFrontmatter separates the text between the opening "---" line and the
// next "---" line from the body after it. Delimiter lines may end in CRLF.
func splitFrontmatter(text string) (frontmatter, body string, err error) {
	first, rest, found := strings.Cut(text, "\n")
	if strings.TrimSuffix(first, "\r") != "---" {
		return "", "", fmt.Errorf("agent file must start with YAML frontmatter")
	}
	var front strings.Builder
	for found {
		var line string
		line, rest, found = strings.Cut(rest, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			return front.String(), rest, nil
		}
		front.WriteString(line)
		if found {
			front.WriteByte('\n')
		}
		if front.Len() > maxFrontmatterBytes {
			return "", "", fmt.Errorf("frontmatter exceeds %d bytes", maxFrontmatterBytes)
		}
	}
	return "", "", fmt.Errorf("unclosed YAML frontmatter")
}

// decodeDocument decodes one YAML mapping that holds no null values into out.
// It applies the checks of parseMapping and rejects fields that out does not
// declare. The root configuration and agent frontmatter are read this way.
func decodeDocument(text string, out any) error {
	if _, err := parseMapping(text, false); err != nil {
		return err
	}
	return decodeStrict(text, out)
}

// decodeStrict decodes text into out and rejects fields that out does not
// declare. Node.Decode cannot do that, so the text is parsed again.
func decodeStrict(text string, out any) error {
	decoder := yamlv3.NewDecoder(strings.NewReader(text))
	decoder.KnownFields(true)
	return decoder.Decode(out)
}

// parseMapping parses text as exactly one YAML document whose root is a
// mapping and applies checkNode to it.
func parseMapping(text string, nullable bool) (*yamlv3.Node, error) {
	decoder := yamlv3.NewDecoder(strings.NewReader(text))
	var document yamlv3.Node
	// Empty text reports io.EOF and leaves no content for the mapping check.
	if err := decoder.Decode(&document); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yamlv3.MappingNode {
		return nil, errNotMapping
	}
	mapping := document.Content[0]
	if err := checkNode(mapping, map[*yamlv3.Node]bool{}, nullable); err != nil {
		return nil, err
	}
	var extra yamlv3.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("must contain exactly one YAML document")
	}
	return mapping, nil
}

// checkNode rejects cyclic aliases, mapping keys that are not unique strings,
// and, unless nullable, null values. In visited, true marks a node on the
// active path and false a checked subtree, so a shared alias is checked once.
func checkNode(node *yamlv3.Node, visited map[*yamlv3.Node]bool, nullable bool) error {
	if active, seen := visited[node]; seen {
		if active {
			return fmt.Errorf("document contains a cyclic YAML alias")
		}
		return nil
	}
	visited[node] = true
	if !nullable && node.Tag == "!!null" {
		return fmt.Errorf("null values are not supported (line %d)", node.Line)
	}
	if node.Kind == yamlv3.AliasNode {
		if err := checkNode(node.Alias, visited, nullable); err != nil {
			return err
		}
	}
	if node.Kind == yamlv3.MappingNode {
		keys := make(map[string]bool, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yamlv3.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("keys must be strings (line %d)", key.Line)
			}
			if keys[key.Value] {
				return fmt.Errorf("duplicate key %q (line %d)", key.Value, key.Line)
			}
			keys[key.Value] = true
		}
	}
	for _, child := range node.Content {
		if err := checkNode(child, visited, nullable); err != nil {
			return err
		}
	}
	visited[node] = false
	return nil
}
