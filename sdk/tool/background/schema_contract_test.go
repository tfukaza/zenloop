package background_test

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/background"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestToolSchemaContracts(t *testing.T) {
	tooltest.CheckSchemaContracts(t, "testdata/tool_schemas.json", background.WaitTool{}, background.WaitAgent{}, background.ListBackground{}, background.CancelBackground{})
}
