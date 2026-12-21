package opensearch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/search"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenSearchFailFastAndMultiInstance(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when addresses missing")
	}
	if _, err := New(nil, WithAddresses("not-a-url")); err == nil {
		t.Fatal("expected fail-fast error for invalid address")
	}

	src := config.NewMemorySource("cfg", map[string]any{
		"search": map[string]any{
			"logs": map[string]any{"addresses": []string{"https://os-logs.internal:9200"}},
			"docs": map[string]any{"addresses": []string{"https://os-docs.internal:9200"}},
		},
	})
	s1, err := New(src.Sub("search.logs"), WithInstanceName("os-logs"))
	if err != nil {
		t.Fatalf("New s1 failed: %v", err)
	}
	s2, err := New(src.Sub("search.docs"), WithInstanceName("os-docs"))
	if err != nil {
		t.Fatalf("New s2 failed: %v", err)
	}
	if s1.Name() == s2.Name() {
		t.Fatal("expected isolated instance names")
	}
}

func TestOpenSearchEngineOperationsWithMemoryTransport(t *testing.T) {
	st, err := New(nil, WithAddresses("http://os.internal:9200"), WithAuth("admin", "secret"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ search.Engine = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	indexCreated := false
	st.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/":
			return jsonResponse(http.StatusOK, `{"version":{"number":"2.18.0"}}`), nil
		case req.Method == http.MethodHead && req.URL.Path == "/articles":
			if !indexCreated {
				return jsonResponse(http.StatusNotFound, ""), nil
			}
			return jsonResponse(http.StatusOK, ""), nil
		case req.Method == http.MethodPut && req.URL.Path == "/articles":
			indexCreated = true
			return jsonResponse(http.StatusOK, `{"acknowledged":true}`), nil
		case req.Method == http.MethodPut && req.URL.Path == "/articles/_doc/doc1":
			return jsonResponse(http.StatusCreated, `{"result":"created"}`), nil
		case req.Method == http.MethodPost && req.URL.Path == "/articles/_bulk":
			raw, _ := io.ReadAll(req.Body)
			if !bytes.Contains(raw, []byte(`"doc2"`)) {
				t.Fatalf("expected bulk body to contain doc2, got %s", string(raw))
			}
			return jsonResponse(http.StatusOK, `{"errors":false}`), nil
		case req.Method == http.MethodPost && req.URL.Path == "/articles/_search":
			return jsonResponse(http.StatusOK, `{
				"hits": {
					"total": {"value": 1},
					"hits": [{"_id": "doc1", "_score": 1.5, "_source": {"title": "Tenon"}}]
				}
			}`), nil
		case req.Method == http.MethodDelete && req.URL.Path == "/articles/_doc/doc1":
			return jsonResponse(http.StatusNotFound, `{"result":"not_found"}`), nil
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
			return nil, nil
		}
	}))

	ctx := context.Background()
	if err := st.HealthCheck(ctx); err == nil {
		t.Fatal("expected error before Start")
	}
	if err := st.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := st.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}
	if err := st.EnsureIndex(ctx, "articles", json.RawMessage(`{"mappings":{}}`)); err != nil {
		t.Fatalf("EnsureIndex failed: %v", err)
	}
	if !indexCreated {
		t.Fatal("expected index to be created on 404")
	}
	if err := st.Index(ctx, "articles", search.Document{ID: "doc1", Body: map[string]string{"title": "Tenon"}}); err != nil {
		t.Fatalf("Index failed: %v", err)
	}
	if err := st.BulkIndex(ctx, "articles", []search.Document{{ID: "doc2", Body: map[string]string{"title": "Starter"}}}); err != nil {
		t.Fatalf("BulkIndex failed: %v", err)
	}
	res, err := st.Search(ctx, search.Query{
		Index:   "articles",
		Keyword: "Tenon",
		Filters: map[string]any{"status": "published"},
		Sort:    []search.SortField{{Field: "created_at", Order: search.SortDesc}},
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if res.Total != 1 || len(res.Hits) != 1 || res.Hits[0].ID != "doc1" {
		t.Fatalf("unexpected search result: %+v", res)
	}
	// Delete 404 应幂等成功
	if err := st.Delete(ctx, "articles", "doc1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if err := st.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}
