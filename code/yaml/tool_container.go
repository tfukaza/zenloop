package yaml

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/toolcontainer"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// ToolContainer holds operator approval for one process's offline tool placement.
type ToolContainer struct {
	manager *toolcontainer.Manager
	clients map[string]code.ClientDefinition
}

// ApproveToolContainer snapshots provider bindings and validates offline placement.
func ApproveToolContainer(ctx context.Context, dir, image, connectors string) (*ToolContainer, error) {
	if image == "" {
		if connectors != "" {
			return nil, fmt.Errorf("MCP connector manifest requires a tool container")
		}
		return nil, nil
	}
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	files, err := workspace.OpenRooted(dir)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	root, err := readRootConfig(ctx, files)
	if err != nil {
		return nil, err
	}
	manager, err := toolcontainer.New(ctx, dir, image)
	if err != nil {
		return nil, err
	}
	if err := manager.LoadConnectors(ctx, connectors); err != nil {
		return nil, err
	}
	if err := manager.ValidateMCP(root.MCP); err != nil {
		return nil, err
	}
	return &ToolContainer{manager: manager, clients: fileClients(root.Session.Clients)}, nil
}

// Placement returns the effective offline execution policy without starting a container.
func (p *ToolContainer) Placement() api.ToolPlacement {
	if p == nil {
		return api.ToolPlacement{Mode: "host"}
	}
	return api.ToolPlacement{Mode: "offline", ImageID: p.manager.ImageID()}
}

func (p *ToolContainer) approveClients(clients map[string]code.ClientDefinition) error {
	if !reflect.DeepEqual(p.clients, clients) {
		return fmt.Errorf("offline provider bindings changed since startup")
	}
	return nil
}

func openWorkspace(dir string, rooted bool) (*workspace.FS, error) {
	if rooted {
		return workspace.OpenRooted(dir)
	}
	return workspace.Open(dir)
}
