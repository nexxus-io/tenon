package search

import (
	"context"
	"encoding/json"
	"testing"
)

func TestNoopEngineImplementsEngine(t *testing.T) {
	var eng Engine = NoopEngine{}
	ctx := context.Background()

	if err := eng.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	if err := eng.EnsureIndex(ctx, "users", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("EnsureIndex failed: %v", err)
	}
	if err := eng.Index(ctx, "users", Document{ID: "1", Body: map[string]any{"name": "alice"}}); err != nil {
		t.Fatalf("Index failed: %v", err)
	}
	if err := eng.BulkIndex(ctx, "users", []Document{{ID: "2", Body: map[string]any{"name": "bob"}}}); err != nil {
		t.Fatalf("BulkIndex failed: %v", err)
	}
	res, err := eng.Search(ctx, Query{Index: "users", Keyword: "alice", Limit: 10})
	if err != nil || res == nil || res.Total != 0 {
		t.Fatalf("unexpected Search result: res=%+v err=%v", res, err)
	}
	if err := eng.Delete(ctx, "users", "1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
}
