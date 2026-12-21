package search

import (
	"context"
	"encoding/json"
)

// SortOrder 表示排序方向。
type SortOrder string

const (
	// SortAsc 升序排列。
	SortAsc SortOrder = "asc"
	// SortDesc 降序排列。
	SortDesc SortOrder = "desc"
)

// SortField 定义单个排序字段。
type SortField struct {
	Field string    `json:"field"`
	Order SortOrder `json:"order"`
}

// Document 表示待写入索引的文档。
type Document struct {
	ID   string `json:"id"`
	Body any    `json:"body"`
}

// Query 定义超级索引通用查询条件。
type Query struct {
	Index   string         `json:"index"`
	Keyword string         `json:"keyword,omitempty"`
	Filters map[string]any `json:"filters,omitempty"`
	Sort    []SortField    `json:"sort,omitempty"`
	Offset  int            `json:"offset,omitempty"`
	Limit   int            `json:"limit,omitempty"`
}

// Hit 表示单条检索命中结果。
type Hit struct {
	ID     string          `json:"id"`
	Score  float64         `json:"score"`
	Source json.RawMessage `json:"source"`
}

// Result 表示检索结果集。
type Result struct {
	Total int64 `json:"total"`
	Hits  []Hit `json:"hits"`
}

// Engine 定义超级索引与检索引擎 SPI（由 starters/opensearch 等实现）。
type Engine interface {
	EnsureIndex(ctx context.Context, index string, mapping json.RawMessage) error
	Index(ctx context.Context, index string, doc Document) error
	BulkIndex(ctx context.Context, index string, docs []Document) error
	Delete(ctx context.Context, index string, id string) error
	Search(ctx context.Context, q Query) (*Result, error)
	Ping(ctx context.Context) error
}

// NoopEngine 是空操作检索引擎实现，适用于未启用检索服务的测试或占位场景。
type NoopEngine struct{}

func (NoopEngine) EnsureIndex(context.Context, string, json.RawMessage) error { return nil }
func (NoopEngine) Index(context.Context, string, Document) error              { return nil }
func (NoopEngine) BulkIndex(context.Context, string, []Document) error        { return nil }
func (NoopEngine) Delete(context.Context, string, string) error               { return nil }
func (NoopEngine) Search(context.Context, Query) (*Result, error)             { return &Result{}, nil }
func (NoopEngine) Ping(context.Context) error                                 { return nil }
