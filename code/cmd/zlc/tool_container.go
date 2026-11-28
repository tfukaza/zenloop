package main

import "flag"

func toolContainerFlags(flags *flag.FlagSet) (image, connectors *string) {
	image = flags.String("tool-container", "", "Run execution tools in an offline container from a trusted local image")
	connectors = flags.String("mcp-connectors", "", "Load approved gateway-backed MCP profiles from an operator manifest")
	return image, connectors
}
