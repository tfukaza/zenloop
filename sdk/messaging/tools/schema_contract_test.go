package tools_test

import (
	"testing"

	p "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestToolSchemaContracts(t *testing.T) {
	tooltest.CheckSchemaContracts(t, "testdata/tool_schemas.json", p.SendDM{}, p.Publish{}, p.CreateChannel{}, p.Subscribe{}, p.Unsubscribe{}, p.ListChannels{}, p.PeekMessages{}, p.DeleteChannel{})
}
