package broker_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

// BenchmarkIdentityAllocation includes server allocations in this process and
// counter-map warmup. Reservation results are discarded; no queues retain history.
func BenchmarkIdentityAllocation(b *testing.B) {
	binary := os.Getenv("ZENLOOP_TEST_VALKEY_BINARY")
	if binary == "" {
		b.Skip("set ZENLOOP_TEST_VALKEY_BINARY for real-Valkey allocation benchmarks")
	}
	if !filepath.IsAbs(binary) {
		b.Fatal("Valkey binary must be absolute")
	}
	for _, kind := range []string{"reserve-batch32", "amortized-cached"} {
		b.Run(kind, func(b *testing.B) {
			base, err := os.MkdirTemp("", "zb-id-bench-")
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = os.RemoveAll(base) })
			ctx, cancel := context.WithTimeout(b.Context(), 2*time.Minute)
			b.Cleanup(cancel)
			cfg := broker.Config{SocketPath: filepath.Join(base, "broker.sock"), DataDir: filepath.Join(base, "data"), ValkeyBinary: binary, Namespace: "bench", Messaging: queueConfig(), MaxClients: 2, MaxPendingChannelOperations: 4, HeartbeatInterval: 200 * time.Millisecond, LeaseDuration: 10 * time.Second}
			server, err := broker.Start(ctx, cfg)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := server.Close(cleanup); err != nil {
					b.Error(err)
				}
			})
			client, err := brokerclient.New(ctx, brokerclient.Config{SocketPath: cfg.SocketPath, Namespace: cfg.Namespace})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := client.Close(cleanup); err != nil {
					b.Error(err)
				}
			})
			reservations := 0
			allocator := wordid.NewAllocator(func(ctx context.Context, n int) ([]string, error) { reservations++; return client.ReserveIDs(ctx, n) })
			b.ReportAllocs()
			for b.Loop() {
				if kind == "reserve-batch32" {
					if _, err := client.ReserveIDs(ctx, wordid.BatchSize); err != nil {
						b.Fatal(err)
					}
				} else {
					if _, err := allocator.Next(ctx, "tool"); err != nil {
						b.Fatal(err)
					}
				}
			}
			if kind == "amortized-cached" && reservations != (b.N+wordid.BatchSize-1)/wordid.BatchSize {
				b.Fatalf("%d calls made %d reservations", b.N, reservations)
			}
		})
	}
}
