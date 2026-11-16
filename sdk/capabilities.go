package sdk

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// NameRules bounds registered names. Nil Allow is unrestricted; an empty Allow
// permits nothing. Deny takes precedence. Rules are capability controls, not a sandbox.
type NameRules struct {
	Allow *[]string
	Deny  []string
}

// CapabilityPolicy limits the capabilities an agent may select.
// A session policy is an additional ceiling shared by every agent.
type CapabilityPolicy struct{ Tools, Skills, Subagents NameRules }

// CapabilityUpdate patches registered selections by name. Omitted names preserve
// selections; false disables without discarding the registered implementation.
type CapabilityUpdate struct{ Tools, Skills, Subagents map[string]bool }

func (r NameRules) permits(name string) bool {
	return (r.Allow == nil || slices.Contains(*r.Allow, name)) && !slices.Contains(r.Deny, name)
}
func (r NameRules) clone() NameRules {
	r.Deny = slices.Clone(r.Deny)
	if r.Allow != nil {
		v := slices.Clone(*r.Allow)
		r.Allow = &v
	}
	return r
}
func (p CapabilityPolicy) clone() CapabilityPolicy {
	return CapabilityPolicy{Tools: p.Tools.clone(), Skills: p.Skills.clone(), Subagents: p.Subagents.clone()}
}
func (u CapabilityUpdate) clone() CapabilityUpdate {
	return CapabilityUpdate{Tools: maps.Clone(u.Tools), Skills: maps.Clone(u.Skills), Subagents: maps.Clone(u.Subagents)}
}
func (u CapabilityUpdate) empty() bool { return len(u.Tools)+len(u.Skills)+len(u.Subagents) == 0 }
func mergeCapabilities(dst *CapabilityUpdate, patch CapabilityUpdate) {
	merge := func(dst *map[string]bool, src map[string]bool) {
		if len(src) == 0 {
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
func selectCapabilities(names []string, overrides map[string]bool, policy, ceiling NameRules) (map[string]bool, error) {
	if len(names) == 0 && len(overrides) == 0 {
		return nil, nil
	}
	selected := make(map[string]bool, len(names))
	for _, name := range names {
		selected[name] = policy.permits(name) && ceiling.permits(name)
	}
	for name, enabled := range overrides {
		if _, ok := selected[name]; !ok {
			return nil, fmt.Errorf("unknown capability %q", name)
		}
		if enabled && (!policy.permits(name) || !ceiling.permits(name)) {
			return nil, fmt.Errorf("capability %q is forbidden", name)
		}
		selected[name] = enabled
	}
	return selected, nil
}
func (p CapabilityPolicy) validate() error {
	for _, rules := range []NameRules{p.Tools, p.Skills, p.Subagents} {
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

// Capabilities returns independently owned effective selections, including false
// entries for registered capabilities that are disabled or forbidden.
func (a *Session) Capabilities() CapabilityUpdate {
	d := a.configuration()
	return d.selected.clone()
}
