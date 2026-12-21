package httpserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/errx"
)

func TestRouterGroupMiddlewaresAndPathParams(t *testing.T) {
	var trace []string
	recordMW := func(tag string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				trace = append(trace, tag+":before")
				next.ServeHTTP(w, r)
				trace = append(trace, tag+":after")
			})
		}
	}

	srv := New(WithMiddleware(recordMW("global")))
	api := srv.Router().Group("/api/v1", recordMW("api"))
	api.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		trace = append(trace, "handler")
		WriteJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("id")})
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/u123", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if body["id"] != "u123" {
		t.Fatalf("expected id u123, got %q", body["id"])
	}

	wantTrace := []string{"global:before", "api:before", "handler", "api:after", "global:after"}
	if !reflect.DeepEqual(trace, wantTrace) {
		t.Fatalf("middleware order mismatch:\ngot:  %v\nwant: %v", trace, wantTrace)
	}
}

func TestWriteErrorAndHealthHandler(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, errx.Forbidden("AUTH_FORBIDDEN", "无权访问"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}

	var errResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error body failed: %v", err)
	}
	if errResp["code"] != "AUTH_FORBIDDEN" {
		t.Fatalf("unexpected error code: %+v", errResp)
	}

	healthRec := httptest.NewRecorder()
	h := HealthHandler(func(context.Context) tenon.HealthReport {
		return tenon.HealthReport{Status: tenon.HealthStatusDown}
	})
	h.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if healthRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for down health, got %d", healthRec.Code)
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe://in-memory" }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 4),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) DialContext(context.Context, string, string) (net.Conn, error) {
	serverConn, clientConn := net.Pipe()
	select {
	case l.conns <- serverConn:
		return clientConn, nil
	case <-l.closed:
		_ = serverConn.Close()
		_ = clientConn.Close()
		return nil, net.ErrClosed
	}
}

func TestStdServerStartAndGracefulStop(t *testing.T) {
	ln := newPipeListener()
	srv := New(WithListener(ln))
	srv.Router().HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"pong": "ok"})
	})

	ctx := context.Background()
	if err := srv.Init(ctx); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: ln.DialContext,
		},
	}
	resp, err := client.Get("http://in-memory/ping")
	if err != nil {
		t.Fatalf("GET /ping failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	// 再次 Stop 应幂等返回 nil
	if err := srv.Stop(stopCtx); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}
