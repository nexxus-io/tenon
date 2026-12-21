package prometheus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/httpserver"
)

func TestPrometheusMultiInstanceIsolationAndMiddlewareMetrics(t *testing.T) {
	if _, err := New(nil, WithPath("metrics-no-slash")); err == nil {
		t.Fatal("expected fail-fast error for path without leading slash")
	}

	p1, err := New(nil, WithInstanceName("prom-api"), WithNamespace("demo"), WithCollectors(false, false))
	if err != nil {
		t.Fatalf("New p1 failed: %v", err)
	}
	p2, err := New(nil, WithInstanceName("prom-admin"), WithNamespace("admin"), WithCollectors(false, false))
	if err != nil {
		t.Fatalf("New p2 failed: %v", err)
	}
	var _ tenon.Module = p1
	var _ tenon.HealthChecker = p1

	if p1.Registry() == p2.Registry() {
		t.Fatal("multi-instance prometheus registries must be isolated")
	}

	ctx := context.Background()
	if err := p1.HealthCheck(ctx); err == nil {
		t.Fatal("expected error before Start")
	}
	if err := p1.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := p1.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	srv := httpserver.New(httpserver.WithMiddleware(p1.Middleware()))
	srv.Router().HandleFunc("GET /api/v1/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("id")})
	})
	p1.RegisterRoute(srv.Router())

	// 1. 发起业务请求（带路径参数）与 404 未命中请求
	rec1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/v1/items/999", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec1.Code)
	}

	rec404 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/random-not-found-path", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec404.Code)
	}

	// 2. 拉取 /metrics 验证 r.Pattern 聚合与防高基数 "unmatched"
	metricsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(metricsRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if metricsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 /metrics, got %d", metricsRec.Code)
	}
	body := metricsRec.Body.String()
	if !strings.Contains(body, `demo_http_requests_total{method="GET",route="GET /api/v1/items/{id}",status="200"} 1`) {
		t.Fatalf("expected pattern-labeled counter in metrics output:\n%s", body)
	}
	if !strings.Contains(body, `demo_http_requests_total{method="GET",route="unmatched",status="404"} 1`) {
		t.Fatalf("expected unmatched label for 404 in metrics output:\n%s", body)
	}
	if strings.Contains(body, "/random-not-found-path") {
		t.Fatalf("metrics must not leak raw high-cardinality 404 path:\n%s", body)
	}

	if err := p1.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}
