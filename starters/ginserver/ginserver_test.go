package ginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

type recordedMetric struct {
	method string
	route  string
	status int
}

type fakeMetricsObserver struct {
	mu       sync.Mutex
	inFlight float64
	records  []recordedMetric
}

func (f *fakeMetricsObserver) OnInFlightChange(delta float64) {
	f.mu.Lock()
	f.inFlight += delta
	f.mu.Unlock()
}

func (f *fakeMetricsObserver) ObserveRequest(method, route string, status int, _ time.Duration) {
	f.mu.Lock()
	f.records = append(f.records, recordedMetric{method: method, route: route, status: status})
	f.mu.Unlock()
}

type memListener struct {
	closed chan struct{}
	once   sync.Once
}

func newMemListener() *memListener             { return &memListener{closed: make(chan struct{})} }
func (l *memListener) Accept() (net.Conn, error) { <-l.closed; return nil, net.ErrClosed }
func (l *memListener) Close() error            { l.once.Do(func() { close(l.closed) }); return nil }
func (l *memListener) Addr() net.Addr          { return nopAddr{} }

type nopAddr struct{}

func (nopAddr) Network() string { return "pipe" }
func (nopAddr) String() string  { return "pipe://ginserver" }

func TestGinServerPathParamCompatMetricsRecoveryAndErrors(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	metrics := &fakeMetricsObserver{}

	st, err := New(nil,
		WithMode(gin.TestMode),
		WithLogger(logger),
		WithMetricsObserver(metrics),
		WithCORS(httpserver.CORSConfig{AllowedOrigins: []string{"https://app.tenon.io"}, AllowCredentials: true}),
		WithListener(newMemListener()),
	)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ httpserver.Server = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	// 1. 通过 httpserver.Router 挂载 Go 1.22+ 风格 {id} 路由，验证 r.PathValue("id")
	admin := st.Router().Group("/api/v1/admin")
	admin.HandleFunc("GET /roles/{id}", func(w http.ResponseWriter, r *http.Request) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{
			"role_id":    r.PathValue("id"),
			"request_id": httpserver.RequestIDFromContext(r.Context()),
		})
	})

	// 2. 挂载一个触发 panic 的原生 Gin 路由，验证 Recovery 转 500 且 Prometheus 准确采集 status=500
	st.Engine().GET("/api/v1/panic", func(*gin.Context) {
		panic("boom in gin")
	})

	ctx := context.Background()
	if err := st.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = st.Stop(ctx) }()

	// 验证 {id} -> :id + r.PathValue("id") + RequestID 透传
	rec1 := httptest.NewRecorder()
	st.Handler().ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/v1/admin/roles/rol_123", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	var body1 map[string]string
	_ = json.Unmarshal(rec1.Body.Bytes(), &body1)
	if body1["role_id"] != "rol_123" || len(body1["request_id"]) != 32 {
		t.Fatalf("unexpected role response: %+v", body1)
	}

	// 验证 panic 被 Recovery 拦截返回标准 500 JSON
	recPanic := httptest.NewRecorder()
	st.Handler().ServeHTTP(recPanic, httptest.NewRequest(http.MethodGet, "/api/v1/panic", nil))
	if recPanic.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d", recPanic.Code)
	}

	// 验证 NoRoute 返回统一 errx 404 JSON，且指标路由归一为 "unmatched"
	rec404 := httptest.NewRecorder()
	st.Handler().ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/no-such-endpoint-xyz", nil))
	if rec404.Code != http.StatusNotFound || !strings.Contains(rec404.Body.String(), "HTTP_NOT_FOUND") {
		t.Fatalf("expected errx 404, got %d body=%s", rec404.Code, rec404.Body.String())
	}

	// 验证 NoMethod 返回统一 errx 405 JSON
	rec405 := httptest.NewRecorder()
	st.Handler().ServeHTTP(rec405, httptest.NewRequest(http.MethodDelete, "/api/v1/admin/roles/rol_123", nil))
	if rec405.Code != http.StatusMethodNotAllowed || !strings.Contains(rec405.Body.String(), "HTTP_METHOD_NOT_ALLOWED") {
		t.Fatalf("expected errx 405, got %d body=%s", rec405.Code, rec405.Body.String())
	}

	// 验证 Prometheus 观测器按 Gin FullPath 采集了全部路由（未命中归为 unmatched）
	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	if metrics.inFlight != 0 {
		t.Fatalf("expected inFlight=0, got %v", metrics.inFlight)
	}
	wantRoutes := map[string]int{
		"GET /api/v1/admin/roles/:id": 200,
		"GET /api/v1/panic":           500,
		"GET unmatched":               404,
	}
	for k, wantStatus := range wantRoutes {
		found := false
		for _, r := range metrics.records {
			if r.method+" "+r.route == k && r.status == wantStatus {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected metric %q with status %d, got %+v", k, wantStatus, metrics.records)
		}
	}
}

func TestGinServerCoexistNativeGinWithAuthAndAuthzMiddleware(t *testing.T) {
	st, err := New(nil, WithMode(gin.TestMode))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	type ctxKey struct{}

	// 模拟 identity.RequireAuth() 标准 httpserver.Middleware（将 user_id 注入 r.Context()）
	authMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			switch tok {
			case "ka1.guest":
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, "usr_guest")))
			case "ka1.admin":
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, "usr_admin")))
			default:
				httpserver.WriteError(w, errx.Unauthorized("UNAUTHORIZED", "未认证"))
			}
		})
	}

	// 模拟 authorization.RequirePermission() 标准 httpserver.Middleware
	requireAdminMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			uid, _ := r.Context().Value(ctxKey{}).(string)
			if uid != "usr_admin" {
				httpserver.WriteError(w, errx.Forbidden("AUTHZ_PERMISSION_DENIED", "无权限"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	// 在原生 Gin 路由组上通过 WrapMiddleware 直接复用 Tenon 标准鉴权/授权中间件
	biz := st.Group("/api/v1/biz", WrapMiddleware(authMW), WrapMiddleware(requireAdminMW))
	biz.GET("/devices/:device_id", func(c *gin.Context) {
		uid, _ := c.Request.Context().Value(ctxKey{}).(string)
		c.JSON(http.StatusOK, gin.H{
			"user_id":   uid,
			"device_id": c.Param("device_id"),
		})
	})

	// 1. 无 Token -> 401
	rec401 := httptest.NewRecorder()
	st.Handler().ServeHTTP(rec401, httptest.NewRequest(http.MethodGet, "/api/v1/biz/devices/dev-1", nil))
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec401.Code)
	}

	// 2. 普通用户 Token -> 403
	req403 := httptest.NewRequest(http.MethodGet, "/api/v1/biz/devices/dev-1", nil)
	req403.Header.Set("Authorization", "Bearer ka1.guest")
	rec403 := httptest.NewRecorder()
	st.Handler().ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec403.Code)
	}

	// 3. 管理员 Token -> 200，且 c.Request.Context() 完整透传 user_id
	req200 := httptest.NewRequest(http.MethodGet, "/api/v1/biz/devices/dev-1", nil)
	req200.Header.Set("Authorization", "Bearer ka1.admin")
	rec200 := httptest.NewRecorder()
	st.Handler().ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec200.Code, rec200.Body.String())
	}
	var out map[string]string
	_ = json.Unmarshal(rec200.Body.Bytes(), &out)
	if out["user_id"] != "usr_admin" || out["device_id"] != "dev-1" {
		t.Fatalf("unexpected biz response: %+v", out)
	}
}

func TestGinServerAllSixModulesRoutesNoConflict(t *testing.T) {
	st, err := New(nil, WithMode(gin.TestMode))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	noop := func(w http.ResponseWriter, _ *http.Request) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	}

	// 一次性挂载全部 6 个通用业务域模块的完整路由（含 v0.1.4 新增），验证在 Gin Radix Tree 下零通配符冲突
	allPatterns := []string{
		// identity (auth + admin users)
		"POST /api/v1/auth/login",
		"POST /api/v1/auth/refresh",
		"POST /api/v1/auth/logout",
		"GET /api/v1/auth/me",
		"GET /api/v1/auth/permissions",
		"POST /api/v1/auth/password",
		"GET /api/v1/admin/users",
		"POST /api/v1/admin/users",
		"PUT /api/v1/admin/users/{id}",
		"POST /api/v1/admin/users/{id}/reset-password",
		// authorization
		"GET /api/v1/admin/authz/roles",
		"POST /api/v1/admin/authz/roles",
		"PUT /api/v1/admin/authz/roles/{role_id}",
		"DELETE /api/v1/admin/authz/roles/{role_id}",
		"GET /api/v1/admin/authz/roles/{role_id}/permissions",
		"PUT /api/v1/admin/authz/roles/{role_id}/permissions",
		"PUT /api/v1/admin/authz/users/{user_id}/roles",
		"GET /api/v1/admin/authz/permissions",
		// organization (已统一使用 {id})
		"GET /api/v1/admin/organizations/tree",
		"POST /api/v1/admin/organizations/",
		"PUT /api/v1/admin/organizations/{id}",
		"DELETE /api/v1/admin/organizations/{id}",
		"GET /api/v1/admin/organizations/{id}/members",
		"POST /api/v1/admin/organizations/{id}/members",
		"DELETE /api/v1/admin/organizations/{id}/members/{user_id}",
		// navigation
		"GET /api/v1/navigation/menus/me",
		"GET /api/v1/admin/navigation/menus",
		"POST /api/v1/admin/navigation/menus",
		"PUT /api/v1/admin/navigation/menus/{id}",
		"DELETE /api/v1/admin/navigation/menus/{id}",
		// audit
		"GET /api/v1/audit/events",
		// dict
		"GET /api/v1/dict/{type_code}/items",
		"GET /api/v1/admin/dict/types",
		"POST /api/v1/admin/dict/types",
		"GET /api/v1/admin/dict/types/{code}/items",
		"DELETE /api/v1/admin/dict/types/{code}",
		"POST /api/v1/admin/dict/items",
		"PUT /api/v1/admin/dict/items/{id}",
		"DELETE /api/v1/admin/dict/items/{id}",
	}
	for _, p := range allPatterns {
		st.Router().HandleFunc(p, noop)
	}
}
