package httpserver

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestIDMiddleware(t *testing.T) {
	srv := New(WithMiddleware(RequestID()))
	srv.Router().HandleFunc("GET /id", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"id": RequestIDFromContext(r.Context())})
	})

	// 1. 未传 Header 时生成 32 位无连字符 hex
	rec1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/id", nil))
	genID := rec1.Header().Get(DefaultRequestIDHeader)
	if len(genID) != 32 {
		t.Fatalf("expected 32-char hex request id, got %q", genID)
	}

	// 2. 传入合法 Header 时原样透传
	req2 := httptest.NewRequest(http.MethodGet, "/id", nil)
	req2.Header.Set(DefaultRequestIDHeader, "trace-abc-123")
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Header().Get(DefaultRequestIDHeader) != "trace-abc-123" {
		t.Fatalf("expected passthrough request id, got %q", rec2.Header().Get(DefaultRequestIDHeader))
	}

	// 3. 传入含非法空白字符的 Header 时自动重写
	req3 := httptest.NewRequest(http.MethodGet, "/id", nil)
	req3.Header.Set(DefaultRequestIDHeader, "bad id\nheader")
	rec3 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec3, req3)
	if len(rec3.Header().Get(DefaultRequestIDHeader)) != 32 {
		t.Fatalf("expected regenerated 32-char hex id for invalid header, got %q", rec3.Header().Get(DefaultRequestIDHeader))
	}
}

func TestRecoveryMiddleware(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	srv := New(WithMiddleware(RequestID(), Recovery(logger)))
	srv.Router().HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) {
		panic("unexpected nil pointer")
	})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != "INTERNAL_ERROR" {
		t.Fatalf("unexpected recovery response: %s", rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), "http panic recovered") {
		t.Fatalf("expected panic log entry, got %s", logBuf.String())
	}
}

func TestCORSMiddleware(t *testing.T) {
	srv := New(WithMiddleware(CORS(CORSConfig{
		AllowedOrigins:   []string{"https://app.tenon.io"},
		AllowCredentials: true,
	})))
	srv.Router().HandleFunc("GET /data", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	})

	// 1. 允许域名的预检请求返回 204 并回显具体 Origin
	preReq := httptest.NewRequest(http.MethodOptions, "/data", nil)
	preReq.Header.Set("Origin", "https://app.tenon.io")
	preReq.Header.Set("Access-Control-Request-Method", http.MethodGet)
	preRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 preflight, got %d", preRec.Code)
	}
	if preRec.Header().Get("Access-Control-Allow-Origin") != "https://app.tenon.io" ||
		preRec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("unexpected CORS headers: %+v", preRec.Header())
	}

	// 2. 未授权域名的预检请求返回 403
	badReq := httptest.NewRequest(http.MethodOptions, "/data", nil)
	badReq.Header.Set("Origin", "https://evil.example.com")
	badReq.Header.Set("Access-Control-Request-Method", http.MethodGet)
	badRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got %d", badRec.Code)
	}
}

func TestAccessLogMiddleware(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	srv := New(WithMiddleware(RequestID(), AccessLog(logger)))
	srv.Router().HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusCreated, map[string]string{"msg": "hi"})
	})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hello", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", rec.Code)
	}
	logOut := logBuf.String()
	if !strings.Contains(logOut, `"msg":"http access"`) || !strings.Contains(logOut, `"status":201`) || !strings.Contains(logOut, `"path":"/hello"`) {
		t.Fatalf("unexpected access log output: %s", logOut)
	}
}
