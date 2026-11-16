package garden_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestHTTPRejectsMalformedRequestsBeforeAdmission(t *testing.T) {
	g := startGarden(t, nil)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", g.cfg.SocketPath)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for _, body := range []string{
		`{"Unexpected":true}`,
		`{"Outgoing":{"Body":"AP8=","Unexpected":true}}`,
		`{"Read":{"MaxMessages":1,"Unexpected":true}}`,
		`{"Options":{"Unexpected":true}}`,
		`{"Delete":{"Unexpected":true}}`,
		`{"AgentID":"!"}`,
		`{} {}`,
		`{} invalid`,
	} {
		t.Run(body, func(t *testing.T) {
			response, err := client.Post("http://garden"+wire.OpenPath, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var result wire.Response
			if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(result.Error(), messaging.ErrInvalidArgument) || result.Client != "" {
				t.Fatalf("malformed request admitted: %+v", result)
			}
		})
	}
	_ = rawOpen(t, g)
}
