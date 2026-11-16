package code

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/compaction"
)

// catalogKey identifies effective file settings, excluding host runtime objects.
func catalogKey(settings AgentConfig) (string, error) {
	data, err := json.Marshal(struct {
		Settings          AgentConfig
		CompactionEnabled bool
		Compaction        compaction.Config
		SummaryModel      ModelDefinition
	}{settings, settings.Compaction.Enabled, settings.Compaction.Config, settings.Compaction.Model})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}
