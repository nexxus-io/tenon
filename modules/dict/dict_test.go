package dict

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/httpserver"
)

type memDictStore struct {
	mu       sync.Mutex
	types    map[string]DictType
	items    map[string]DictItem
	dbReads  int
}

func newMemDictStore() *memDictStore {
	return &memDictStore{
		types: make(map[string]DictType),
		items: make(map[string]DictItem),
	}
}

func (s *memDictStore) Ping(context.Context) error { return nil }
func (s *memDictStore) CreateType(_ context.Context, t DictType) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.types[t.Code]; exists {
		return ErrDictTypeDuplicate
	}
	s.types[t.Code] = t
	return nil
}
func (s *memDictStore) GetTypeByCode(_ context.Context, code string) (DictType, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.types[code]
	if !ok {
		return DictType{}, ErrDictTypeNotFound
	}
	return t, nil
}
func (s *memDictStore) ListTypes(context.Context) ([]DictType, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DictType, 0, len(s.types))
	for _, t := range s.types {
		out = append(out, t)
	}
	return out, nil
}
func (s *memDictStore) SoftDeleteType(_ context.Context, code string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.types[code]; !ok {
		return ErrDictTypeNotFound
	}
	delete(s.types, code)
	return nil
}
func (s *memDictStore) CreateItem(_ context.Context, item DictItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cur := range s.items {
		if cur.TypeCode == item.TypeCode && cur.Value == item.Value {
			return ErrDictItemDuplicate
		}
	}
	s.items[item.ID] = item
	return nil
}
func (s *memDictStore) GetItemByID(_ context.Context, id string) (DictItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok {
		return DictItem{}, ErrDictItemNotFound
	}
	return item, nil
}
func (s *memDictStore) UpdateItem(_ context.Context, item DictItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[item.ID]; !ok {
		return ErrDictItemNotFound
	}
	s.items[item.ID] = item
	return nil
}
func (s *memDictStore) SoftDeleteItem(_ context.Context, id string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[id]; !ok {
		return ErrDictItemNotFound
	}
	delete(s.items, id)
	return nil
}
func (s *memDictStore) ListActiveItemsByType(_ context.Context, typeCode string) ([]DictItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dbReads++
	var out []DictItem
	for _, item := range s.items {
		if item.TypeCode == typeCode && item.Status == "active" {
			out = append(out, item)
		}
	}
	return out, nil
}
func (s *memDictStore) ListAllItemsByType(_ context.Context, typeCode string) ([]DictItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []DictItem
	for _, item := range s.items {
		if item.TypeCode == typeCode {
			out = append(out, item)
		}
	}
	return out, nil
}

type memDictCache struct {
	mu      sync.Mutex
	entries map[string][]DictItem
}

func newMemDictCache() *memDictCache {
	return &memDictCache{entries: make(map[string][]DictItem)}
}

func (c *memDictCache) GetItems(_ context.Context, typeCode string) ([]DictItem, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[typeCode]
	return v, ok, nil
}
func (c *memDictCache) SetItems(_ context.Context, typeCode string, items []DictItem) error {
	c.mu.Lock()
	c.entries[typeCode] = append([]DictItem(nil), items...)
	c.mu.Unlock()
	return nil
}
func (c *memDictCache) DeleteItems(_ context.Context, typeCode string) error {
	c.mu.Lock()
	delete(c.entries, typeCode)
	c.mu.Unlock()
	return nil
}

func TestDictCacheReadThroughInvalidationAndHTTPRoute(t *testing.T) {
	store := newMemDictStore()
	cache := newMemDictCache()
	mod, err := NewWithStores(store, cache)
	if err != nil {
		t.Fatalf("NewWithStores failed: %v", err)
	}
	var _ tenon.Module = mod
	var _ tenon.HealthChecker = mod

	ctx := context.Background()
	if _, err := mod.Service().CreateType(ctx, CreateTypeInput{Code: "env_type", Name: "环境类型"}); err != nil {
		t.Fatalf("CreateType failed: %v", err)
	}
	prodItem, err := mod.Service().CreateItem(ctx, CreateItemInput{
		TypeCode: "env_type",
		Label:    "生产环境",
		Value:    "prod",
		Extra:    json.RawMessage(`{"color":"red"}`),
	})
	if err != nil {
		t.Fatalf("CreateItem failed: %v", err)
	}

	// 1. 首次查询走 DB 并回填缓存
	items, err := mod.Service().ListItemsByType(ctx, "env_type")
	if err != nil || len(items) != 1 || store.dbReads != 1 {
		t.Fatalf("expected 1 item and 1 db read, got items=%d dbReads=%d err=%v", len(items), store.dbReads, err)
	}

	// 2. 二次查询直接命中缓存，不查 DB
	items, err = mod.Service().ListItemsByType(ctx, "env_type")
	if err != nil || len(items) != 1 || store.dbReads != 1 {
		t.Fatalf("expected cache hit with dbReads=1, got dbReads=%d err=%v", store.dbReads, err)
	}

	// 3. 更新字典项必须主动失效缓存，下次查询反映最新值
	newLabel := "线上生产"
	if _, err := mod.Service().UpdateItem(ctx, prodItem.ID, UpdateItemInput{Label: &newLabel}); err != nil {
		t.Fatalf("UpdateItem failed: %v", err)
	}
	items, err = mod.Service().ListItemsByType(ctx, "env_type")
	if err != nil || len(items) != 1 || items[0].Label != "线上生产" || store.dbReads != 2 {
		t.Fatalf("expected cache invalidation and updated label, got items=%+v dbReads=%d err=%v", items, store.dbReads, err)
	}

	// 4. HTTP GET /api/v1/dict/{type_code}/items 与管理端包含 disabled 项验证
	disabledItem, err := mod.Service().CreateItem(ctx, CreateItemInput{
		TypeCode: "env_type",
		Label:    "已废弃环境",
		Value:    "legacy",
	})
	if err != nil {
		t.Fatalf("CreateItem legacy failed: %v", err)
	}
	disabledStatus := "disabled"
	if _, err := mod.Service().UpdateItem(ctx, disabledItem.ID, UpdateItemInput{Status: &disabledStatus}); err != nil {
		t.Fatalf("UpdateItem disabled failed: %v", err)
	}

	srv := httpserver.New()
	noopAuth := func(next http.Handler) http.Handler { return next }
	mod.RegisterRoutes(srv.Router(), noopAuth)
	mod.RegisterAdminRoutes(srv.Router(), noopAuth, nil)

	// 业务读接口仅返回启用项
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/dict/env_type/items", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items []DictItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Items) != 1 || resp.Items[0].Label != "线上生产" {
		t.Fatalf("unexpected HTTP dict response: %+v err=%v", resp, err)
	}

	// 管理接口返回包含 disabled 在内的完整字典项
	recAdmin := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recAdmin, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dict/types/env_type/items", nil))
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin dict items, got %d body=%s", recAdmin.Code, recAdmin.Body.String())
	}
	var adminResp struct {
		Items []DictItem `json:"items"`
	}
	if err := json.Unmarshal(recAdmin.Body.Bytes(), &adminResp); err != nil || len(adminResp.Items) != 2 {
		t.Fatalf("expected 2 items (active + disabled) from admin endpoint, got %+v err=%v", adminResp, err)
	}
}
