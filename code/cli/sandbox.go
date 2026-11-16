package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
)

// Adapter build files populate this registry; the standard CLI includes none.
var sandboxFactories = map[string]func(image string) (sandbox.Backend, error){}

func sandboxBackendList() string {
	names := make([]string, 0, len(sandboxFactories))
	for name := range sandboxFactories {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func newSandboxBackend(name, image string) (sandbox.Backend, error) {
	factory, ok := sandboxFactories[name]
	if !ok {
		return nil, fmt.Errorf("sandbox backend %q is not compiled in; enable its adapter build tag with -tags zenloop_sandbox_%s (compiled backends: %s)", name, name, sandboxBackendList())
	}
	return factory(image)
}
