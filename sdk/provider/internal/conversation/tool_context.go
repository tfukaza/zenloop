package conversation

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ProjectToolPrefix applies a provider's reset to the completed portion of a
// request. A newly restarted prefix uses the current catalog as its baseline.
func ProjectToolPrefix(ctx context.Context, req model.Request, restart bool, reset func(context.Context, []model.Message) ([]model.Message, error)) (model.ToolRequestProjection, error) {
	if !restart && req.ToolReplayStart() == 0 {
		return model.ToolRequestProjection{Request: req}, nil
	}
	in := req.Input()
	boundary := in.ToolReplayStart
	if restart {
		boundary = len(in.Messages)
		if in.ActiveTools != nil {
			in.Tools = in.ActiveTools
		}
		in.ToolUpdates = nil
	}
	if boundary < 0 || boundary > len(in.Messages) {
		return model.ToolRequestProjection{}, fmt.Errorf("invalid tool replay boundary %d", boundary)
	}
	for i := boundary - 1; i >= 0; i-- {
		msg := in.Messages[i]
		if msg.Role() == model.Developer {
			continue
		}
		if msg.Role() == model.Assistant && msg.ToolCalls().Len() != 0 {
			return model.ToolRequestProjection{}, model.ErrToolExposureResetUnsafe
		}
		break
	}
	if boundary > 0 {
		prefix, err := reset(ctx, in.Messages[:boundary])
		if err != nil {
			return model.ToolRequestProjection{}, err
		}
		in.Messages = append(prefix, in.Messages[boundary:]...)
	}
	in.ToolReplayStart = boundary
	return model.ToolRequestProjection{Request: model.NewRequest(in), RestartedPrefix: restart}, nil
}
