package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestProvidersRejectNullGenerationResponse(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("null"))
			}))
			defer server.Close()
			m, err := a.new(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}}))
			if err == nil || !out.Message.Replay().Empty() {
				t.Fatalf("null response accepted: %+v %v", out, err)
			}
			if requests.Load() != 1 {
				t.Fatalf("null response retried: %d", requests.Load())
			}
		})
	}
}
