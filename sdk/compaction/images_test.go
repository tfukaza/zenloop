package compaction_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/model"
	"image"
	"image/png"
	"strings"
	"testing"
)

func TestImageCompactionInspectsOnlyOlderImagesOnce(t *testing.T) {
	var raw bytes.Buffer
	png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 2, 3)))
	im, err := model.NewImage("image/png", raw.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			images := 0
			calls := 0
			summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				msg := r.Messages().At(0)
				if strings.Contains(msg.Text(), base64.StdEncoding.EncodeToString(raw.Bytes())) {
					t.Fatal("base64 entered transcript")
				}
				for _, p := range msg.Content() {
					if !p.Image.Empty() {
						images++
						if images > 2 {
							t.Fatal("repeated image")
						}
						if !strings.Contains(msg.Text(), "historical message") || (!strings.Contains(msg.Text(), "text checkpoint") && !strings.Contains(msg.Text(), "visual fact checkpoint")) {
							t.Fatal("missing image provenance/checkpoint")
						}
						return answer("visual fact checkpoint"), nil
					}
				}
				return answer("text checkpoint"), nil
			})
			cfg := config(summary)
			cfg.Images = enabled
			cfg.SummaryInputWindowTokens = 20000
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s := session(t, &primary{count: counter}, c, nil)
			err = s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error {
				return ctx.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Content: []model.ContentPart{{Text: strings.Repeat("old data ", 700)}, {Image: im}, {Image: im}}})}, {Message: model.NewMessage(model.MessageInput{Role: model.User, Content: []model.ContentPart{{Text: "recent"}, {Image: im}}})}}}))
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = run(t, s); err != nil {
				t.Fatal(err)
			}
			want := 0
			if enabled {
				want = 2
			}
			if images != want || calls != want+1 {
				t.Fatalf("images=%d calls=%d", images, calls)
			}
			checkpoint := s.ContextWindow().At(0).Message.Text()
			if enabled && !strings.Contains(checkpoint, "visual fact") {
				t.Fatalf("visual fact omitted: %s", checkpoint)
			}
		})
	}
}
