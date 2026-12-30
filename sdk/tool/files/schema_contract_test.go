package files_test

import (
	"testing"

	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestToolSchemaContracts(t *testing.T) {
	tooltest.CheckSchemaContracts(t, "testdata/tool_schemas.json", filetools.Search{}, filetools.WriteFile{}, filetools.EditFile{}, filetools.Glob{}, filetools.ReadFile{})
}
