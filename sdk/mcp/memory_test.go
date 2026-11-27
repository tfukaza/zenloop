package mcp_test

import (
	"fmt"
	"runtime"
	"strconv"
	"testing"

	zenmcp "github.com/tfukaza/zenloop/sdk/mcp"
)

// BenchmarkMCPCatalogMemory measures retained Go-client heap with the server in a
// separate process. Run with -benchtime=1x for a small catalog-size comparison.
// The host-retained-B metric excludes external server memory; GC noise can affect it.
func BenchmarkMCPCatalogMemory(b *testing.B) {
	for _, count := range []int{0, 100, 1000} {
		b.Run(fmt.Sprintf("tools_%d", count), func(b *testing.B) {
			cfg, _ := stdioConfig(b)
			cfg.Env["ZENLOOP_MCP_TEST_TOOLS"] = strconv.Itoa(count)
			var retained int64
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				client, err := zenmcp.Connect(b.Context(), map[string]zenmcp.ServerConfig{"fixture": cfg})
				if err != nil {
					b.Fatal(err)
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				runtime.KeepAlive(client)
				retained += int64(after.HeapAlloc) - int64(before.HeapAlloc)
				if err := client.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(retained)/float64(b.N), "host-retained-B")
		})
	}
}
