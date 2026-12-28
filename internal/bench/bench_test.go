package bench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp-gate/internal/security"
	"mcp-gate/internal/server"
	"mcp-gate/internal/tunnel"
)

func runBenchSteps(b *testing.B, steps []toolStep) {
	b.Helper()
	dir := b.TempDir()
	if err := buildFixture(dir); err != nil {
		b.Fatal(err)
	}
	_, reg, err := newBenchEnv(dir, false)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	var totalBytes, totalCalls, totalTrunc int64

	for b.Loop() {
		before := reg.Stats()
		for _, st := range steps {
			_, _ = reg.Call(ctx, st.name, json.RawMessage(st.args))
		}
		after := reg.Stats()
		totalBytes += after.TotalResponseBytes - before.TotalResponseBytes
		totalCalls += after.TotalCalls - before.TotalCalls
		totalTrunc += after.TotalTruncated - before.TotalTruncated
	}
	n := float64(b.N)
	b.ReportMetric(float64(totalBytes)/n, "resp-bytes/op")
	b.ReportMetric(float64(totalCalls)/n, "calls/op")
	if totalCalls > 0 {
		b.ReportMetric(float64(totalTrunc)/float64(totalCalls), "trunc-rate")
	}
}

func BenchmarkS1ExploreNaive(b *testing.B) {
	runBenchSteps(b, []toolStep{
		{"list_directory", `{"path":"pkg"}`},
		{"batch_search", `{"queries":[{"type":"text","pattern":"AlphaHandler","path":"pkg"}]}`},
		{"batch_search", `{"queries":[{"type":"text","pattern":"BetaHandler","path":"pkg"}]}`},
		{"batch_search", `{"queries":[{"type":"text","pattern":"GammaHandler","path":"pkg"}]}`},
		{"batch_search", `{"queries":[{"type":"text","pattern":"DeltaHandler","path":"pkg"}]}`},
		{"read_file", `{"path":"pkg/alpha.go"}`},
		{"read_file", `{"path":"pkg/beta.go"}`},
		{"read_file", `{"path":"pkg/gamma.go"}`},
		{"read_file", `{"path":"pkg/delta.go"}`},
	})
}

func BenchmarkS1ExploreBatched(b *testing.B) {
	runBenchSteps(b, []toolStep{
		{"batch_search", `{"queries":[{"type":"text","pattern":"AlphaHandler","path":"pkg"},{"type":"text","pattern":"BetaHandler","path":"pkg"},{"type":"text","pattern":"GammaHandler","path":"pkg"},{"type":"text","pattern":"DeltaHandler","path":"pkg"}]}`},
		{"quick_outline", `{"paths":["pkg/alpha.go","pkg/beta.go","pkg/gamma.go","pkg/delta.go"]}`},
		{"read_slices", `{"lineRanges":["pkg/alpha.go:1-12","pkg/beta.go:1-12","pkg/gamma.go:1-12","pkg/delta.go:1-12"]}`},
	})
}

func BenchmarkS1SearchSymbolRelated(b *testing.B) {
	runBenchSteps(b, []toolStep{
		{"batch_search", `{"queries":[{"type":"symbol","pattern":"AlphaHandler","path":"pkg"},{"type":"related","pattern":"pkg/alpha.go"}]}`},
	})
}

func BenchmarkS3LargePayload(b *testing.B) {
	runBenchSteps(b, []toolStep{
		{"read_file", `{"path":"data/large.log"}`},
		{"read_slices", `{"lineRanges":["data/large.log:1-400"]}`},
		{"batch_search", `{"queries":[{"type":"text","pattern":"AlphaHandler","path":"data/large.log"}]}`},
	})
}

func BenchmarkS5ToolsListRPC(b *testing.B) {
	dir := b.TempDir()
	if err := buildFixture(dir); err != nil {
		b.Fatal(err)
	}
	cfg, reg, err := newBenchEnv(dir, false)
	if err != nil {
		b.Fatal(err)
	}
	h := server.New(cfg, reg, security.NewOAuthStore(""), tunnel.NewManager(cfg)).Handler()
	urlPath := "/mcp/" + cfg.GetToken()
	var totalBytes int64

	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, urlPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Host = "127.0.0.1:9494"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		totalBytes += int64(rec.Body.Len())
	}
	b.ReportMetric(float64(totalBytes)/float64(b.N), "wire-bytes/op")
}
