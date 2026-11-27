// Command images demonstrates retained image input and explicit image enablement without a provider.
package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"log"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type inspector struct{ enabled bool }

func (*inspector) ModelID() string             { return "local-image-example" }
func (*inspector) ImageInputFormats() []string { return []string{"image/png"} }
func (m *inspector) Generate(_ context.Context, r model.Request) (model.Response, error) {
	seen := false
	for _, msg := range r.Messages().All() {
		for _, part := range msg.Content() {
			seen = seen || !part.Image.Empty()
		}
	}
	if seen != m.enabled {
		return model.Response{}, fmt.Errorf("image delivery: got %v, want %v", seen, m.enabled)
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: fmt.Sprintf("Native image delivery enabled: %v", seen)}), StopReason: model.Complete}, nil
}
func run(ctx context.Context) error {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		return err
	}
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		return err
	}
	m := &inspector{}
	session, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	if err = session.StartInput(sdk.UserMessage{Content: []model.ContentPart{{Text: "Inspect this image."}, {Image: im}}}); err != nil {
		return err
	}
	if _, err = session.Wait(ctx); err != nil {
		return err
	}
	enabled := true
	handle, err := session.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Images: &enabled}})
	if err != nil {
		return err
	}
	if _, err = handle.Wait(ctx); err != nil {
		return err
	}
	m.enabled = true
	if err = session.Start("Inspect the retained image now."); err != nil {
		return err
	}
	if _, err = session.Wait(ctx); err != nil {
		return err
	}
	fmt.Println("Image retained while disabled and delivered after explicit enablement.")
	return nil
}
func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
}
