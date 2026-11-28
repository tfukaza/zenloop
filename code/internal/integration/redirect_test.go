package integration_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func redirectResponse(r *http.Request, target string) *http.Response {
	response := boundaryResponse(r, http.StatusTemporaryRedirect, io.NopCloser(strings.NewReader("")))
	response.Header.Set("Location", target)
	return response
}

func TestProviderRedirectsStayOnConfiguredOrigin(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, target := range []string{
				"https://outside.invalid/collect",
				"https://origin.invalid:8443/collect",
				"http://origin.invalid/collect",
			} {
				t.Run(target, func(t *testing.T) {
					var targets, hooks int
					client := &http.Client{
						CheckRedirect: func(*http.Request, []*http.Request) error { hooks++; return nil },
						Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
							defer r.Body.Close()
							if _, err := io.Copy(io.Discard, r.Body); err != nil {
								return nil, err
							}
							if r.URL.Scheme != "https" || r.URL.Host != "origin.invalid" {
								targets++
								return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(a.complete("done")))), nil
							}
							return redirectResponse(r, target), nil
						}),
					}
					m, err := a.new("https://origin.invalid", client)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := m.Generate(t.Context(), boundaryRequest()); err == nil {
						t.Fatal("redirect outside the configured origin succeeded")
					}
					if targets != 0 || hooks != 0 {
						t.Fatalf("unsafe redirect reached target or caller hook: targets=%d hooks=%d", targets, hooks)
					}

					request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://origin.invalid/source", strings.NewReader("caller request"))
					if err != nil {
						t.Fatal(err)
					}
					response, err := client.Do(request)
					if err != nil {
						t.Fatalf("adapter changed caller's redirect policy: %v", err)
					}
					response.Body.Close()
					if targets != 1 || hooks != 1 {
						t.Fatalf("caller's original client no longer follows redirects: targets=%d hooks=%d", targets, hooks)
					}
				})
			}
		})
	}
}

func TestProviderSameOriginRedirectsPreserveRequestAndCallerPolicy(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, reject := range []bool{false, true} {
				t.Run(fmt.Sprintf("callerRejects=%t", reject), func(t *testing.T) {
					policyErr := errors.New("caller rejected redirect")
					var original []byte
					var targets, hooks int
					client := &http.Client{
						CheckRedirect: func(*http.Request, []*http.Request) error {
							hooks++
							if reject {
								return policyErr
							}
							return nil
						},
						Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
							defer r.Body.Close()
							body, err := io.ReadAll(r.Body)
							if err != nil {
								return nil, err
							}
							if r.URL.Path != "/redirected" {
								original = body
								return redirectResponse(r, "/redirected"), nil
							}
							targets++
							if r.Method != http.MethodPost || !bytes.Equal(body, original) || r.Header.Get(a.authHeader) != a.authValue {
								return nil, errors.New("same-origin redirect changed method, body, or credentials")
							}
							return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(a.complete("done")))), nil
						}),
					}
					m, err := a.new("https://origin.invalid", client)
					if err != nil {
						t.Fatal(err)
					}
					out, err := m.Generate(t.Context(), boundaryRequest())
					if reject {
						if !errors.Is(err, policyErr) || targets != 0 {
							t.Fatalf("caller rejection lost: err=%v targets=%d", err, targets)
						}
					} else if err != nil || out.Message.Text() != "done" || targets != 1 {
						t.Fatalf("same-origin redirect failed: err=%v targets=%d text=%q", err, targets, out.Message.Text())
					}
					if hooks != 1 {
						t.Fatalf("caller redirect hook invoked %d times", hooks)
					}
				})
			}
		})
	}
}

func TestProviderDefaultRedirectLimit(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				r.Body.Close()
				calls++
				if calls > 10 {
					return nil, errors.New("default redirect limit was not enforced")
				}
				return redirectResponse(r, "/loop"), nil
			})}
			m, err := a.new("https://origin.invalid", client)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(t.Context(), boundaryRequest()); err == nil || calls != 10 {
				t.Fatalf("redirect loop: err=%v calls=%d", err, calls)
			}
		})
	}
}
