package yaml

import (
	"github.com/tfukaza/zenloop/sdk/configfile"
	yamlv3 "go.yaml.in/yaml/v3"
)

func parseConfig(text string, out any) error {
	if _, err := parseYAMLMapping(text); err != nil {
		return err
	}
	return configfile.DecodeKnown(text, out)
}

func parseYAMLMapping(text string) (*yamlv3.Node, error) {
	return configfile.Mapping(text, false)
}
