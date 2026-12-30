package sdk

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// The discovery names must not take the form <Type>Name of a struct in this
// package: zenloop-toolgen would then treat that hand-written tool as generated.
const (
	searchToolsName = model.ClientSearchToolName
	loadToolsName   = "load_tools"
)

var discoveryToolNames = []string{searchToolsName, loadToolsName}

type discoveryTool struct {
	kind  string
	agent *Session
}

func (t discoveryTool) BindAgent(a *Session) tool.Tool { t.agent = a; return t }

func (t discoveryTool) Definition() tool.Definition {
	properties := map[string]any{}
	required := []string{}
	description := "Search permitted deferred tools by tool or namespace name and description substring. Results contain metadata only. Exact names do not load tools. Use " + loadToolsName + " before native invocation."
	if t.kind == searchToolsName {
		properties["filter"] = map[string]any{"type": "string"}
		properties["namespace"] = map[string]any{"type": "string", "description": "Optional exact namespace name."}
		properties["cursor"] = map[string]any{"type": "string"}
	} else {
		description = "Expose named deferred tools for native calls starting with the next model request. This acknowledges loading without returning schemas or executing the tools. Use canonical names directly when supplied by skills or prompts; prior search is not required. Batch all desired names together."
		properties["names"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1}
		required = []string{"names"}
	}
	return tool.Definition{Name: t.kind, Description: description, Parameters: map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}
}

func (t discoveryTool) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(c, raw)
	return tool.Result{Data: data}, err
}

func (t discoveryTool) executeObject(c tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := c.Err(); err != nil {
		return nil, err
	}
	if t.agent == nil {
		return nil, fmt.Errorf("discovery tool requires agent binding")
	}
	a := t.agent
	a.mu.Lock()
	d := a.turnPrepared
	if d == nil {
		d = a.preparedDefinition
	}
	a.mu.Unlock()
	if t.kind == loadToolsName {
		var in struct {
			Names []string `json:"names"`
		}
		if err := tool.DecodeArguments(raw, &in); err != nil {
			return nil, err
		}
		if len(in.Names) == 0 {
			return nil, fmt.Errorf("names must not be empty")
		}
		if model.ToolLoadingCapabilitiesOf(d.parameters.Model).ClientSearch {
			return nil, fmt.Errorf("use %s to load tools on this model", searchToolsName)
		}
		names := slices.Clone(in.Names)
		sort.Strings(names)
		names = slices.Compact(names)
		for _, n := range names {
			if model.HostedDeferredSearch(d.parameters.Model) && d.deferredNames[n] {
				return nil, fmt.Errorf("use provider tool search for %q", n)
			}
			if _, exists := d.tools.Lookup(n); !exists || !d.selected.Tools[n] {
				return nil, fmt.Errorf("tool %q is unavailable for loading", n)
			}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := c.Err(); err != nil {
			return nil, err
		}
		for _, n := range names {
			if d.deferredNames[n] && !a.canRetainDeferredLocked(d, n) {
				return nil, fmt.Errorf("tool %q must be enabled in the baseline configuration to retain a load", n)
			}
		}
		if a.pendingLoads == nil {
			a.pendingLoads = map[string]bool{}
		}
		for _, n := range names {
			if d.deferredNames[n] {
				a.pendingLoads[n] = true
			}
		}
		return json.Marshal(map[string]any{"names": names, "available_from": "next_model_request"})
	}
	var in struct {
		Filter    string `json:"filter"`
		Namespace string `json:"namespace"`
		Cursor    string `json:"cursor"`
	}
	if err := tool.DecodeArguments(raw, &in); err != nil {
		return nil, err
	}
	names := []string{}
	for n := range d.deferredNames {
		if d.selected.Tools[n] && !model.HostedDeferredSearch(d.parameters.Model) && (in.Namespace == "" || d.namespaceOf[n].Name == in.Namespace) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	loaded := a.deferredExposure(d)
	type entry struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Source      string `json:"source"`
		Namespace   string `json:"namespace,omitempty"`
		Loaded      bool   `json:"loaded"`
	}
	entries := []entry{}
	exact := slices.Contains(names, in.Filter)
	for _, n := range names {
		if err := c.Err(); err != nil {
			return nil, err
		}
		implementation, _ := d.tools.Lookup(n)
		def := implementation.Definition()
		description := def.Description
		if def.DescriptionCallback != nil {
			var err error
			description, err = def.DescriptionCallback(tool.DescriptionContext{Context: c.Context, Agent: c.Agent.Clone(), AllowTool: func(name string) bool { return allowsBridgeTool(d, name) }})
			if err != nil {
				return nil, err
			}
		}
		if exact && n != in.Filter {
			continue
		}
		if in.Filter != "" && n != in.Filter && !strings.Contains(strings.ToLower(n+" "+description+" "+d.namespaceOf[n].Name+" "+d.namespaceOf[n].Description), strings.ToLower(in.Filter)) {
			continue
		}
		source := "host"
		if group := d.namespaceOf[n]; d.mcpToolNames[n] && group.Name != "" {
			source = group.Name
		} else if v, ok := tool.Implementation(implementation).(interface{ Source() string }); ok {
			source = v.Source()
		}
		entries = append(entries, entry{n, description, source, d.namespaceOf[n].Name, loaded[n]})
	}
	identityEntries := slices.Clone(entries)
	for i := range identityEntries {
		identityEntries[i].Loaded = false
	}
	identity, _ := json.Marshal(struct {
		Filter    string
		Namespace string
		Names     []entry
	}{in.Filter, in.Namespace, identityEntries})
	sum := sha256.Sum256(identity)
	prefix := fmt.Sprintf("%x", sum[:12])
	offset := 0
	if in.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		if err != nil {
			return nil, fmt.Errorf("invalid search cursor")
		}
		parts := strings.Split(string(decoded), ":")
		if len(parts) != 2 || parts[0] != prefix {
			return nil, fmt.Errorf("invalid search cursor")
		}
		offset, err = strconv.Atoi(parts[1])
		if err != nil || offset < 0 || offset >= len(entries) {
			return nil, fmt.Errorf("invalid search cursor")
		}
	}
	end := offset
	for end < len(entries) && end < offset+20 {
		candidate, err := json.Marshal(entries[offset : end+1])
		if err != nil {
			return nil, err
		}
		if len(candidate) > 60<<10 {
			if end == offset {
				return nil, fmt.Errorf("tool metadata exceeds search result size limit")
			}
			break
		}
		end++
	}
	var next *string
	if end < len(entries) {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(prefix + ":" + strconv.Itoa(end)))
		next = &cursor
	}
	return json.Marshal(map[string]any{"tools": entries[offset:end], "next_cursor": next})
}

var _ AgentTool = discoveryTool{}
