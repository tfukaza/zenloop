// Package capability defines rules and selections for named agent capabilities.
package capability

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Rules bounds registered names. Nil Allow is unrestricted. An empty Allow
// permits nothing, and Deny takes precedence.
type Rules struct {
	Allow *[]string `yaml:"allow"`
	Deny  []string  `yaml:"deny"`
}

// Policy limits the capabilities an agent may select.
// A session policy is an additional ceiling shared by every agent.
type Policy struct {
	Tools     Rules `yaml:"tools"`
	Skills    Rules `yaml:"skills"`
	Subagents Rules `yaml:"subagents"`
}

// Update patches registered selections by name. Omitted names preserve
// selections; false disables without discarding the registered implementation.
type Update struct {
	Tools     map[string]bool `yaml:"tools"`
	Skills    map[string]bool `yaml:"skills"`
	Subagents map[string]bool `yaml:"subagents"`
}

// Permits reports whether the rule allows the name.
func (r Rules) Permits(name string) bool {
	return (r.Allow == nil || slices.Contains(*r.Allow, name)) && !slices.Contains(r.Deny, name)
}
func (r Rules) clone() Rules {
	r.Deny = slices.Clone(r.Deny)
	if r.Allow != nil {
		v := slices.Clone(*r.Allow)
		r.Allow = &v
	}
	return r
}

// Clone returns an independent copy of the policy.
func (p Policy) Clone() Policy {
	return Policy{Tools: p.Tools.clone(), Skills: p.Skills.clone(), Subagents: p.Subagents.clone()}
}

// Clone returns independent copies of the selection maps.
func (u Update) Clone() Update {
	return Update{Tools: maps.Clone(u.Tools), Skills: maps.Clone(u.Skills), Subagents: maps.Clone(u.Subagents)}
}

// IsEmpty reports whether the update contains any selections.
func (u Update) IsEmpty() bool { return len(u.Tools)+len(u.Skills)+len(u.Subagents) == 0 }

// Merge copies the supplied selections into an owned destination. A nonnil
// empty patch map makes a nil destination map nonnil.
func (dst *Update) Merge(patch Update) {
	merge := func(dst *map[string]bool, src map[string]bool) {
		if src == nil {
			return
		}
		if *dst == nil {
			*dst = map[string]bool{}
		}
		maps.Copy(*dst, src)
	}
	merge(&dst.Tools, patch.Tools)
	merge(&dst.Skills, patch.Skills)
	merge(&dst.Subagents, patch.Subagents)
}

// Select applies the agent rules and session ceiling to the registered names.
func Select(names []string, overrides map[string]bool, policy, ceiling Rules) (map[string]bool, error) {
	if len(names) == 0 && len(overrides) == 0 {
		return nil, nil
	}
	selected := make(map[string]bool, len(names))
	for _, name := range names {
		selected[name] = Permits(name, policy, ceiling)
	}
	for name, enabled := range overrides {
		if _, ok := selected[name]; !ok {
			return nil, fmt.Errorf("unknown capability %q", name)
		}
		if enabled && !Permits(name, policy, ceiling) {
			return nil, fmt.Errorf("capability %q is forbidden", name)
		}
		selected[name] = enabled
	}
	return selected, nil
}

// Validate checks that each list has unique, nonblank names.
func (p Policy) Validate() error {
	for _, rules := range []Rules{p.Tools, p.Skills, p.Subagents} {
		lists := [][]string{rules.Deny}
		if rules.Allow != nil {
			lists = append(lists, *rules.Allow)
		}
		for _, names := range lists {
			seen := map[string]bool{}
			for _, name := range names {
				if strings.TrimSpace(name) == "" || seen[name] {
					return fmt.Errorf("capability rule names must be nonblank and unique")
				}
				seen[name] = true
			}
		}
	}
	return nil
}

// Permits reports whether every rule allows the name.
func Permits(name string, rules ...Rules) bool {
	for _, rule := range rules {
		if !rule.Permits(name) {
			return false
		}
	}
	return true
}
