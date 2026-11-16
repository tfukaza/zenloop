package inception

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestInputRejectsInvalidNativeReplayShape(t *testing.T) {
	m := &Model{}
	for _, blocks := range [][]model.JSON{nil, {model.NewJSON([]byte(`{}`)), model.NewJSON([]byte(`{}`))}} {
		request := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: model.NewReplay("inception", "", "", blocks)})}})
		if _, err := m.input(request); err == nil {
			t.Fatal("invalid replay shape accepted")
		}
	}
}
