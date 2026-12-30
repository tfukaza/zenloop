package shell_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestToolSchemaContracts(t *testing.T) {
	tooltest.CheckSchemaContracts(t, "testdata/tool_schemas.json", shell.Shell{})
}
