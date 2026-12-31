package checkpoint

import (
	"path/filepath"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// ValidIdentity checks that a persisted agent ID can be used as a local name.
func ValidIdentity(id string) bool {
	return filepath.IsLocal(id) && filepath.Base(id) == id && !strings.ContainsAny(id, "\\") && len(id) <= messaging.MaxAgentIDBytes
}
