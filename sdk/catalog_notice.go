package sdk

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/tfukaza/zenloop/sdk/skill"
)

func updateErrorNotice(err error) string {
	var b strings.Builder
	b.WriteString("<configuration-update-error>\nThe queued update was rejected; the previous configuration remains active.")
	if err != nil {
		b.WriteByte('\n')
		writePromptText(&b, err.Error())
	}
	b.WriteString("\n</configuration-update-error>")
	return b.String()
}

// catalogNotice describes committed catalogs, never an enqueue-time prediction.
func catalogNotice(before, after *preparedDefinition, patch AgentUpdate) string {
	var b strings.Builder
	b.WriteString("Agent configuration updated.\n<catalog-update>\n")
	changed := false
	if patch.changesSkills() {
		old := make(map[string]skill.Definition, len(before.skills))
		for _, s := range before.skills {
			old[s.Name] = s
		}
		for _, s := range after.skills {
			previous, found := old[s.Name]
			if !found {
				catalogChange(&b, "skill", "added", s.Name)
				changed = true
			} else if !reflect.DeepEqual(previous, s) {
				catalogChange(&b, "skill", "updated", s.Name)
				changed = true
			}
			delete(old, s.Name)
		}
		for _, s := range before.skills {
			if _, removed := old[s.Name]; removed {
				catalogChange(&b, "skill", "removed", s.Name)
				changed = true
			}
		}
	}
	if patch.Subagents != nil {
		old := make(map[string]*preparedDefinition, len(before.subagents))
		for _, d := range before.subagents {
			old[d.name] = d
		}
		for _, d := range after.subagents {
			previous, found := old[d.name]
			if !found {
				catalogChange(&b, "subagent", "added", d.name)
				changed = true
			} else if !sameCatalogRecipe(previous, d, make(map[definitionPair]bool)) {
				catalogChange(&b, "subagent", "updated", d.name)
				changed = true
			}
			delete(old, d.name)
		}
		for _, d := range before.subagents {
			if _, removed := old[d.name]; removed {
				catalogChange(&b, "subagent", "removed", d.name)
				changed = true
			}
		}
	}
	if !changed {
		b.WriteString("No catalog changes.\n")
	}
	b.WriteString("</catalog-update>")
	return b.String()
}

func catalogChange(b *strings.Builder, kind, action, name string) {
	fmt.Fprintf(b, "<%s action=\"%s\">", kind, action)
	writePromptText(b, name)
	fmt.Fprintf(b, "</%s>\n", kind)
}

type definitionPair struct{ before, after *preparedDefinition }

func sameCatalogRecipe(a, b *preparedDefinition, seen map[definitionPair]bool) bool {
	if a == b || seen[definitionPair{a, b}] {
		return true
	}
	if a.name != b.name || a.description != b.description || a.catalogKey != b.catalogKey || len(a.subagents) != len(b.subagents) {
		return false
	}
	seen[definitionPair{a, b}] = true
	for i, child := range a.subagents {
		if !sameCatalogRecipe(child, b.subagents[i], seen) {
			return false
		}
	}
	return true
}

// consumeUpdateNotices releases notices only when their request is dispatched.
func (a *Session) consumeUpdateNotices(n int) {
	if n == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.updateNotices[:n])
	a.updateNotices = a.updateNotices[n:]
}
