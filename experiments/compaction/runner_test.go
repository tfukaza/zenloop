package main

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveBudgetMustBeFiniteAndPositive(t *testing.T) {
	for _, budget := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -1} {
		if positiveFinite(budget) {
			t.Errorf("accepted budget %g", budget)
		}
	}
	if !positiveFinite(0.01) {
		t.Error("rejected a finite positive budget")
	}
}

func TestPricingRequiresAllRates(t *testing.T) {
	for _, tc := range []struct {
		name, rates string
		valid       bool
	}{
		{"complete", `"cache_read_per_million":0.1,"five_minute_cache_write_per_million":2.5`, true},
		{"missing read", `"five_minute_cache_write_per_million":2.5`, false},
		{"negative write", `"cache_read_per_million":0.1,"five_minute_cache_write_per_million":-2.5`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "prices.json")
			if err := os.WriteFile(file, []byte(`{"currency":"USD","uncached_per_million":2,"output_per_million":10,`+tc.rates+"}"), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := readPricing(file)
			if (err == nil) != tc.valid || tc.valid && (got.CacheRead != 0.1 || got.CacheWrite != 2.5) {
				t.Fatalf("pricing = %+v, error = %v", got, err)
			}
		})
	}
}

func TestTrialJoinsCanceledCountBeforeReadingMeter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	taskCtx, cancelTask := context.WithCancel(ctx)
	defer cancelTask()
	entered, exited := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/count_tokens" {
			t.Error("generation started after the count was canceled")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
		case <-ctx.Done():
		}
		close(exited)
	}))
	defer server.Close()

	observer := newMeter(10, io.Discard)
	run, err := newTrial(ctx, server.URL, observer, newFixture("independent", 1), continuous, "cancel-count", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := run.close(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	}()
	go func() {
		select {
		case <-entered:
			cancelTask()
		case <-ctx.Done():
		}
	}()
	result, err := run.task(taskCtx, 1)
	if !errors.Is(err, context.Canceled) || result.Passed || result.Primary.Requests != 0 || observer.spent != 0 {
		t.Fatalf("canceled count: result=%+v, err=%v, spend=%g", result, err, observer.spent)
	}
	select {
	case <-exited:
	case <-ctx.Done():
		t.Fatal("canceled count did not exit")
	}
}
