package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

func httpAdapters(t testing.TB) []adapter {
	all := adapters(t)
	return append(all, adapter{
		name: "inception", path: "/v1/chat/completions", authHeader: "Authorization", authValue: "Bearer test-key",
		new: func(base string, client *http.Client) (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base + "/v1", HTTPClient: client}, inception.ModelConfig{Model: "fake"})
		},
		complete: func(text string) string {
			return fmt.Sprintf(`{"id":"complete","model":"fake","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`, text)
		},
	})
}

type boundaryTransport func(*http.Request) (*http.Response, error)

func (f boundaryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func boundaryResponse(r *http.Request, status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: body, Request: r}
}

func boundaryRequest() model.Request {
	return model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "inspect"})}})
}

func TestProviderHTTPRequestsAndErrors(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
				t.Run(fmt.Sprint(status), func(t *testing.T) {
					var calls atomic.Int32
					client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
						calls.Add(1)
						defer r.Body.Close()
						if r.Method != http.MethodPost || r.URL.String() != "https://boundary.invalid/prefix"+a.path {
							return nil, fmt.Errorf("unexpected method or prefixed endpoint: %s %s", r.Method, r.URL)
						}
						if r.Header.Get(a.authHeader) != a.authValue || r.Header.Get("Content-Type") != "application/json" {
							return nil, errors.New("missing authentication or JSON content type")
						}
						if a.name == "anthropic" && r.Header.Get("Anthropic-Version") != "2026-10-21" {
							return nil, errors.New("Claude API version missing or changed")
						}
						if _, err := io.ReadAll(r.Body); err != nil {
							return nil, err
						}
						body := a.complete("done")
						if status != http.StatusOK {
							body = `{"error":{"message":"scripted failure","type":"rate_limit_error","code":"slow_down"}}`
						}
						resp := boundaryResponse(r, status, io.NopCloser(strings.NewReader(body)))
						resp.Header.Set("X-Request-Id", "scripted-request")
						resp.Header.Set("Retry-After", "0")
						return resp, nil
					})}
					m, err := a.new("https://boundary.invalid/prefix", client)
					if err != nil {
						t.Fatal(err)
					}
					out, err := m.Generate(context.Background(), boundaryRequest())
					if status == http.StatusOK {
						if err != nil || out.Message.Text() != "done" {
							t.Fatalf("successful response: %+v, %v", out, err)
						}
					} else {
						var apiErr *provider.APIError
						if !errors.As(err, &apiErr) || apiErr.Provider != a.name || apiErr.StatusCode != status || apiErr.RequestID != "scripted-request" || apiErr.Type != "rate_limit_error" || apiErr.Code != "slow_down" || apiErr.Message != "scripted failure" {
							t.Fatalf("HTTP error is not inspectable: %#v, %v", apiErr, err)
						}
					}
					if calls.Load() != 1 {
						t.Fatalf("hidden retries: %d requests", calls.Load())
					}
				})
			}
		})
	}
}

type boundaryBody struct {
	io.Reader
	closed atomic.Int32
}

func (b *boundaryBody) Close() error { b.closed.Add(1); return nil }

type boundaryReader func([]byte) (int, error)

func (f boundaryReader) Read(p []byte) (int, error) { return f(p) }

func TestProviderResponseBodyOwnership(t *testing.T) {
	readErr := errors.New("scripted final read failure")
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, scenario := range []string{"success", "HTTP error", "malformed JSON", "read failure during JSON", "read failure after valid JSON"} {
				t.Run(scenario, func(t *testing.T) {
					status, text := http.StatusOK, a.complete("done")
					if scenario == "HTTP error" {
						status, text = http.StatusBadRequest, `{"error":{"message":"invalid"}}`
					}
					if scenario == "malformed JSON" {
						text = `{"incomplete":`
					}
					if scenario == "read failure during JSON" {
						text = `{"partial":`
					}
					readFailure := strings.HasPrefix(scenario, "read failure")
					var reader io.Reader = strings.NewReader(text)
					if readFailure {
						reader = io.MultiReader(reader, boundaryReader(func([]byte) (int, error) { return 0, readErr }))
					}
					body := &boundaryBody{Reader: reader}
					m, err := a.new("https://boundary.invalid", &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
						r.Body.Close()
						return boundaryResponse(r, status, body), nil
					})})
					if err != nil {
						t.Fatal(err)
					}
					_, err = m.Generate(context.Background(), boundaryRequest())
					if (err == nil) != (scenario == "success") {
						t.Fatalf("unexpected response outcome: %v", err)
					}
					if readFailure && !errors.Is(err, readErr) {
						t.Fatalf("read failure lost: %v", err)
					}
					if body.closed.Load() == 0 {
						t.Fatal("response body remains open")
					}
				})
			}
		})
	}
}

func TestProviderCancellation(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, duringRead := range []bool{false, true} {
				t.Run(fmt.Sprintf("duringRead=%t", duringRead), func(t *testing.T) {
					started := make(chan struct{})
					body := &boundaryBody{}
					m, err := a.new("https://boundary.invalid", &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
						r.Body.Close()
						if !duringRead {
							close(started)
							<-r.Context().Done()
							return nil, r.Context().Err()
						}
						body.Reader = boundaryReader(func([]byte) (int, error) {
							close(started)
							<-r.Context().Done()
							return 0, r.Context().Err()
						})
						return boundaryResponse(r, http.StatusOK, body), nil
					})})
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					done := make(chan error, 1)
					go func() { _, err := m.Generate(ctx, boundaryRequest()); done <- err }()
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
						t.Fatal("request did not reach cancellation boundary")
					}
					select {
					case err := <-done:
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("cancellation identity lost: %v", err)
						}
						if duringRead && body.closed.Load() == 0 {
							t.Fatal("canceled response remains open")
						}
					case <-time.After(3 * time.Second):
						t.Fatal("canceled request did not return")
					}
				})
			}
		})
	}
}

func TestProviderConcurrentRequestsAreIsolated(t *testing.T) {
	const concurrent = 8
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ready := make(chan struct{}, concurrent)
			release := make(chan struct{})
			m, err := a.new("https://boundary.invalid", &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				data, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				text := ""
				for i := range concurrent {
					candidate := fmt.Sprintf("request-%d", i)
					if bytes.Contains(data, []byte(`"`+candidate+`"`)) {
						if text != "" {
							return nil, errors.New("two concurrent prompts in one request")
						}
						text = candidate
					}
				}
				if text == "" {
					return nil, errors.New("request prompt missing")
				}
				ready <- struct{}{}
				select {
				case <-release:
					return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(a.complete(text)))), nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			})})
			if err != nil {
				t.Fatal(err)
			}
			var workers sync.WaitGroup
			failures := make(chan error, concurrent)
			for i := range concurrent {
				workers.Go(func() {
					want := fmt.Sprintf("request-%d", i)
					out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: want})}}))
					if err != nil || out.Message.Text() != want {
						failures <- fmt.Errorf("request %d: text=%q, error=%v", i, out.Message.Text(), err)
					}
				})
			}
			for range concurrent {
				select {
				case <-ready:
				case <-ctx.Done():
					workers.Wait()
					t.Fatal("concurrent requests did not all reach transport")
				}
			}
			close(release)
			workers.Wait()
			close(failures)
			for err := range failures {
				t.Error(err)
			}
		})
	}
}
