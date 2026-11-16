package anthropic_test

import "github.com/tfukaza/zenloop/sdk/model"

func testToolDefinition(input model.ToolDefinitionInput) model.ToolDefinition {
	definition, err := model.NewToolDefinition(input)
	if err != nil {
		panic(err)
	}
	return definition
}
