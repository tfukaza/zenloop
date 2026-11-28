package workflow

import (
	"fmt"
	"io"

	"github.com/tfukaza/zenloop/sdk/configfile"
)

const maxDefinitionBytes = 1 << 20

// LoadTeam loads a standalone team recipe supplied by the caller.
func LoadTeam(source io.Reader) (Team, error) {
	var team Team
	err := load(source, &team)
	if err == nil {
		err = validateHeader(team.Kind, "Team", team.Name, team.Version)
	}
	return team, err
}

// Load loads a standalone workflow recipe supplied by the caller.
func Load(source io.Reader) (Workflow, error) {
	var flow Workflow
	err := load(source, &flow)
	if err == nil {
		err = validateHeader(flow.Kind, "Workflow", flow.Name, flow.Version)
	}
	return flow, err
}

func load(source io.Reader, dest any) error {
	if source == nil {
		return fmt.Errorf("definition source is required")
	}
	data, err := io.ReadAll(io.LimitReader(source, maxDefinitionBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxDefinitionBytes {
		return fmt.Errorf("definition exceeds %d bytes", maxDefinitionBytes)
	}
	text := string(data)
	if _, err = configfile.Mapping(text, true); err != nil {
		return err
	}
	return configfile.DecodeKnown(text, dest)
}

func validateHeader(kind, expected, name string, version int) error {
	if kind != expected || version != 1 {
		return fmt.Errorf("%s requires version 1", expected)
	}
	if !definitionName.MatchString(name) {
		return fmt.Errorf("invalid %s name %q", expected, name)
	}
	return nil
}
