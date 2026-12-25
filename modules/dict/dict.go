// Package dict 提供 Tenon 的系统字典管理模块（PostgreSQL 持久化 + Valkey 缓存读穿透与主动失效）。
package dict

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	vk "github.com/valkey-io/valkey-go"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

//go:embed sql/001_dict.sql
var schemaSQL string

// SchemaSQL 返回 Navicat 兼容的 dict Schema 建表 SQL。
func SchemaSQL() string { return schemaSQL }

// Migrate 在目标 PostgreSQL 连接池上幂等执行 dict Schema 建表。
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("dict: postgres pool is required")
	}
	_, err := pool.Exec(ctx, schemaSQL)
	return err
}

var (
	ErrInvalidDict       = errx.BadRequest("DICT_INVALID", "字典参数不合法")
	ErrDictTypeNotFound  = errx.NotFound("DICT_TYPE_NOT_FOUND", "字典类型不存在")
	ErrDictTypeDuplicate = errx.Conflict("DICT_TYPE_DUPLICATE", "字典类型编码已存在")
	ErrDictItemNotFound  = errx.NotFound("DICT_ITEM_NOT_FOUND", "字典项不存在")
	ErrDictItemDuplicate = errx.Conflict("DICT_ITEM_DUPLICATE", "同一字典类型下的字典项值已存在")
)

// DictType 表示系统字典类型实体。
type DictType struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Remark    string    `json:"remark,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DictItem 表示系统字典项实体。
type DictItem struct {
	ID        string          `json:"id"`
	TypeCode  string          `json:"type_code"`
	Label     string          `json:"label"`
	Value     string          `json:"value"`
	SortOrder int             `json:"sort_order"`
	IsDefault bool            `json:"is_default"`
	Status    string          `json:"status"`
	Extra     json.RawMessage `json:"extra,omitempty"`
	Remark    string          `json:"remark,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// CreateTypeInput 定义创建字典类型入参。
type CreateTypeInput struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Remark string `json:"remark"`
}

// CreateItemInput 定义创建字典项入参。
type CreateItemInput struct {
	TypeCode  string          `json:"type_code"`
	Label     string          `json:"label"`
	Value     string          `json:"value"`
	SortOrder int             `json:"sort_order"`
	IsDefault bool            `json:"is_default"`
	Extra     json.RawMessage `json:"extra,omitempty"`
	Remark    string          `json:"remark"`
}

// UpdateItemInput 定义更新字典项入参。
type UpdateItemInput struct {
	Label     *string         `json:"label,omitempty"`
	SortOrder *int            `json:"sort_order,omitempty"`
	IsDefault *bool           `json:"is_default,omitempty"`
	Status    *string         `json:"status,omitempty"`
	Extra     json.RawMessage `json:"extra,omitempty"`
	Remark    *string         `json:"remark,omitempty"`
}

// DictStore 定义字典持久化存储接口。
type DictStore interface {
	Ping(ctx context.Context) error
	CreateType(ctx context.Context, t DictType) error
	GetTypeByCode(ctx context.Context, code string) (DictType, error)
	ListTypes(ctx context.Context) ([]DictType, error)
	SoftDeleteType(ctx context.Context, code string, updatedAt time.Time) error
	CreateItem(ctx context.Context, item DictItem) error
	GetItemByID(ctx context.Context, id string) (DictItem, error)
	UpdateItem(ctx context.Context, item DictItem) error
	SoftDeleteItem(ctx context.Context, id string, updatedAt time.Time) error
	ListActiveItemsByType(ctx context.Context, typeCode string) ([]DictItem, error)
	ListAllItemsByType(ctx context.Context, typeCode string) ([]DictItem, error)
}

// DictCache 定义字典项缓存接口（由 Valkey 实现，读穿透 + 写删主动失效）。
type DictCache interface {
	GetItems(ctx context.Context, typeCode string) ([]DictItem, bool, error)
	SetItems(ctx context.Context, typeCode string, items []DictItem) error
	DeleteItems(ctx context.Context, typeCode string) error
}

// PermissionGuard 生成权限校验中间件。
type PermissionGuard func(permission string) httpserver.Middleware

// ValkeyDictCache 基于 Valkey 实现字典项缓存，默认 Key 格式：tenon:dict:items:<type_code>。
type ValkeyDictCache struct {
	client vk.Client
	prefix string
	ttl    time.Duration
}

// NewValkeyDictCache 创建 Valkey 字典缓存，默认前缀 "tenon:"，默认 TTL 10 分钟。
func NewValkeyDictCache(client vk.Client, keyPrefix string, ttl time.Duration) (*ValkeyDictCache, error) {
	if client == nil {
		return nil, errors.New("dict: valkey client is required")
	}
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "tenon:"
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &ValkeyDictCache{client: client, prefix: keyPrefix, ttl: ttl}, nil
}

func (c *ValkeyDictCache) cacheKey(typeCode string) string {
	return c.prefix + "dict:items:" + strings.TrimSpace(typeCode)
}

func (c *ValkeyDictCache) GetItems(ctx context.Context, typeCode string) ([]DictItem, bool, error) {
	raw, err := c.client.Do(ctx, c.client.B().Get().Key(c.cacheKey(typeCode)).Build()).ToString()
	if err != nil {
		if vk.IsValkeyNil(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var items []DictItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, false, nil
	}
	return items, true, nil
}

func (c *ValkeyDictCache) SetItems(ctx context.Context, typeCode string, items []DictItem) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return c.client.Do(ctx, c.client.B().Set().Key(c.cacheKey(typeCode)).Value(string(raw)).Px(c.ttl).Build()).Error()
}

func (c *ValkeyDictCache) DeleteItems(ctx context.Context, typeCode string) error {
	return c.client.Do(ctx, c.client.B().Del().Key(c.cacheKey(typeCode)).Build()).Error()
}

// PostgresDictStore 是基于 PostgreSQL 的字典存储实现。
type PostgresDictStore struct {
	pool *pgxpool.Pool
}

// NewPostgresDictStore 创建 PostgreSQL 字典存储。
func NewPostgresDictStore(pool *pgxpool.Pool) (*PostgresDictStore, error) {
	if pool == nil {
		return nil, errors.New("dict: postgres pool is required")
	}
	return &PostgresDictStore{pool: pool}, nil
}

func (s *PostgresDictStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *PostgresDictStore) CreateType(ctx context.Context, t DictType) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO dict.dict_types (id, code, name, status, remark, created_at, updated_at, del_flag)
		VALUES ($1,$2,$3,$4,$5,$6,$7,0)
	`, t.ID, t.Code, t.Name, t.Status, t.Remark, t.CreatedAt, t.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDictTypeDuplicate
		}
		return err
	}
	return nil
}

func (s *PostgresDictStore) GetTypeByCode(ctx context.Context, code string) (DictType, error) {
	var t DictType
	err := s.pool.QueryRow(ctx, `
		SELECT id, code, name, status, remark, created_at, updated_at
		FROM dict.dict_types WHERE code = $1 AND del_flag = 0
	`, code).Scan(&t.ID, &t.Code, &t.Name, &t.Status, &t.Remark, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DictType{}, ErrDictTypeNotFound
		}
		return DictType{}, err
	}
	return t, nil
}

func (s *PostgresDictStore) ListTypes(ctx context.Context) ([]DictType, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, code, name, status, remark, created_at, updated_at
		FROM dict.dict_types WHERE del_flag = 0 ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DictType
	for rows.Next() {
		var t DictType
		if err := rows.Scan(&t.ID, &t.Code, &t.Name, &t.Status, &t.Remark, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *PostgresDictStore) SoftDeleteType(ctx context.Context, code string, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE dict.dict_types SET del_flag = 1, updated_at = $2 WHERE code = $1 AND del_flag = 0`, code, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDictTypeNotFound
	}
	return nil
}

func (s *PostgresDictStore) CreateItem(ctx context.Context, item DictItem) error {
	extra := item.Extra
	if len(extra) == 0 {
		extra = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO dict.dict_items (id, type_code, label, value, sort_order, is_default, status, extra, remark, created_at, updated_at, del_flag)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,0)
	`, item.ID, item.TypeCode, item.Label, item.Value, item.SortOrder, item.IsDefault, item.Status, extra, item.Remark, item.CreatedAt, item.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDictItemDuplicate
		}
		return err
	}
	return nil
}

func (s *PostgresDictStore) GetItemByID(ctx context.Context, id string) (DictItem, error) {
	var item DictItem
	err := s.pool.QueryRow(ctx, `
		SELECT id, type_code, label, value, sort_order, is_default, status, extra, remark, created_at, updated_at
		FROM dict.dict_items WHERE id = $1 AND del_flag = 0
	`, id).Scan(&item.ID, &item.TypeCode, &item.Label, &item.Value, &item.SortOrder, &item.IsDefault, &item.Status, &item.Extra, &item.Remark, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DictItem{}, ErrDictItemNotFound
		}
		return DictItem{}, err
	}
	return item, nil
}

func (s *PostgresDictStore) UpdateItem(ctx context.Context, item DictItem) error {
	extra := item.Extra
	if len(extra) == 0 {
		extra = json.RawMessage(`{}`)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE dict.dict_items
		SET label = $2, sort_order = $3, is_default = $4, status = $5, extra = $6, remark = $7, updated_at = $8
		WHERE id = $1 AND del_flag = 0
	`, item.ID, item.Label, item.SortOrder, item.IsDefault, item.Status, extra, item.Remark, item.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDictItemNotFound
	}
	return nil
}

func (s *PostgresDictStore) SoftDeleteItem(ctx context.Context, id string, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE dict.dict_items SET del_flag = 1, updated_at = $2 WHERE id = $1 AND del_flag = 0`, id, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDictItemNotFound
	}
	return nil
}

func (s *PostgresDictStore) ListActiveItemsByType(ctx context.Context, typeCode string) ([]DictItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, type_code, label, value, sort_order, is_default, status, extra, remark, created_at, updated_at
		FROM dict.dict_items
		WHERE type_code = $1 AND del_flag = 0 AND status = 'active'
		ORDER BY sort_order ASC, created_at ASC
	`, typeCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DictItem
	for rows.Next() {
		var item DictItem
		if err := rows.Scan(&item.ID, &item.TypeCode, &item.Label, &item.Value, &item.SortOrder, &item.IsDefault, &item.Status, &item.Extra, &item.Remark, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *PostgresDictStore) ListAllItemsByType(ctx context.Context, typeCode string) ([]DictItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, type_code, label, value, sort_order, is_default, status, extra, remark, created_at, updated_at
		FROM dict.dict_items
		WHERE type_code = $1 AND del_flag = 0
		ORDER BY sort_order ASC, created_at ASC
	`, typeCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DictItem
	for rows.Next() {
		var item DictItem
		if err := rows.Scan(&item.ID, &item.TypeCode, &item.Label, &item.Value, &item.SortOrder, &item.IsDefault, &item.Status, &item.Extra, &item.Remark, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// Service 实现字典管理与 Valkey 缓存读穿透/主动失效逻辑。
type Service struct {
	store DictStore
	cache DictCache
	nowFn func() time.Time
}

// NewService 创建字典领域服务（cache 可选，传入 ValkeyDictCache 启用缓存）。
func NewService(store DictStore, cache DictCache) (*Service, error) {
	if store == nil {
		return nil, errors.New("dict: store is required")
	}
	return &Service{
		store: store,
		cache: cache,
		nowFn: func() time.Time { return time.Now().UTC() },
	}, nil
}

// CreateType 新增字典类型。
func (s *Service) CreateType(ctx context.Context, in CreateTypeInput) (DictType, error) {
	code := strings.TrimSpace(in.Code)
	name := strings.TrimSpace(in.Name)
	if code == "" || name == "" {
		return DictType{}, ErrInvalidDict
	}
	id, err := newHexID()
	if err != nil {
		return DictType{}, err
	}
	now := s.nowFn()
	t := DictType{
		ID:        id,
		Code:      code,
		Name:      name,
		Status:    "active",
		Remark:    strings.TrimSpace(in.Remark),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.CreateType(ctx, t); err != nil {
		return DictType{}, err
	}
	return t, nil
}

// ListTypes 列出全部有效字典类型。
func (s *Service) ListTypes(ctx context.Context) ([]DictType, error) {
	return s.store.ListTypes(ctx)
}

// DeleteType 删除字典类型并主动清理对应 Valkey 缓存。
func (s *Service) DeleteType(ctx context.Context, code string) error {
	trimmed := strings.TrimSpace(code)
	if err := s.store.SoftDeleteType(ctx, trimmed, s.nowFn()); err != nil {
		return err
	}
	if s.cache != nil {
		_ = s.cache.DeleteItems(ctx, trimmed)
	}
	return nil
}

// CreateItem 新增字典项并主动失效对应字典类型的 Valkey 缓存。
func (s *Service) CreateItem(ctx context.Context, in CreateItemInput) (DictItem, error) {
	typeCode := strings.TrimSpace(in.TypeCode)
	label := strings.TrimSpace(in.Label)
	value := strings.TrimSpace(in.Value)
	if typeCode == "" || label == "" || value == "" {
		return DictItem{}, ErrInvalidDict
	}
	if _, err := s.store.GetTypeByCode(ctx, typeCode); err != nil {
		return DictItem{}, err
	}
	id, err := newHexID()
	if err != nil {
		return DictItem{}, err
	}
	now := s.nowFn()
	item := DictItem{
		ID:        id,
		TypeCode:  typeCode,
		Label:     label,
		Value:     value,
		SortOrder: in.SortOrder,
		IsDefault: in.IsDefault,
		Status:    "active",
		Extra:     in.Extra,
		Remark:    strings.TrimSpace(in.Remark),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.CreateItem(ctx, item); err != nil {
		return DictItem{}, err
	}
	if s.cache != nil {
		_ = s.cache.DeleteItems(ctx, typeCode)
	}
	return item, nil
}

// UpdateItem 修改字典项并主动失效对应 Valkey 缓存。
func (s *Service) UpdateItem(ctx context.Context, id string, in UpdateItemInput) (DictItem, error) {
	item, err := s.store.GetItemByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return DictItem{}, err
	}
	if in.Label != nil {
		trimmed := strings.TrimSpace(*in.Label)
		if trimmed == "" {
			return DictItem{}, ErrInvalidDict
		}
		item.Label = trimmed
	}
	if in.SortOrder != nil {
		item.SortOrder = *in.SortOrder
	}
	if in.IsDefault != nil {
		item.IsDefault = *in.IsDefault
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "disabled" {
			return DictItem{}, ErrInvalidDict
		}
		item.Status = *in.Status
	}
	if len(in.Extra) > 0 {
		item.Extra = in.Extra
	}
	if in.Remark != nil {
		item.Remark = strings.TrimSpace(*in.Remark)
	}
	item.UpdatedAt = s.nowFn()

	if err := s.store.UpdateItem(ctx, item); err != nil {
		return DictItem{}, err
	}
	if s.cache != nil {
		_ = s.cache.DeleteItems(ctx, item.TypeCode)
	}
	return item, nil
}

// DeleteItem 删除字典项并主动失效对应 Valkey 缓存。
func (s *Service) DeleteItem(ctx context.Context, id string) error {
	item, err := s.store.GetItemByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if err := s.store.SoftDeleteItem(ctx, item.ID, s.nowFn()); err != nil {
		return err
	}
	if s.cache != nil {
		_ = s.cache.DeleteItems(ctx, item.TypeCode)
	}
	return nil
}

// ListItemsByType 查询指定字典类型的启用字典项列表（优先命中 Valkey 读穿透缓存）。
func (s *Service) ListItemsByType(ctx context.Context, typeCode string) ([]DictItem, error) {
	code := strings.TrimSpace(typeCode)
	if code == "" {
		return nil, ErrInvalidDict
	}
	if s.cache != nil {
		if items, hit, err := s.cache.GetItems(ctx, code); err == nil && hit {
			return items, nil
		}
	}
	items, err := s.store.ListActiveItemsByType(ctx, code)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []DictItem{}
	}
	if s.cache != nil {
		_ = s.cache.SetItems(ctx, code, items)
	}
	return items, nil
}

// ListAllItemsByType 查询指定字典类型的完整字典项列表（含 disabled，供管理后台使用，不走启用项缓存）。
func (s *Service) ListAllItemsByType(ctx context.Context, typeCode string) ([]DictItem, error) {
	code := strings.TrimSpace(typeCode)
	if code == "" {
		return nil, ErrInvalidDict
	}
	items, err := s.store.ListAllItemsByType(ctx, code)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []DictItem{}
	}
	return items, nil
}

// Options 定义 dict 模块装配参数。
type Options struct {
	ValkeyKeyPrefix string
	CacheTTL        time.Duration
}

// Module 是受 tenon.App 托管的系统字典模块。
type Module struct {
	svc   *Service
	store DictStore
}

// New 使用 PostgreSQL 连接池与可选 Valkey 缓存客户端显式装配 dict 模块。
func New(pool *pgxpool.Pool, cacheClient vk.Client, opts Options) (*Module, error) {
	store, err := NewPostgresDictStore(pool)
	if err != nil {
		return nil, err
	}
	var cache DictCache
	if cacheClient != nil {
		cache, err = NewValkeyDictCache(cacheClient, opts.ValkeyKeyPrefix, opts.CacheTTL)
		if err != nil {
			return nil, err
		}
	}
	return NewWithStores(store, cache)
}

// NewWithStores 允许通过自定义存储与缓存接口装配模块（便于离线单元测试）。
func NewWithStores(store DictStore, cache DictCache) (*Module, error) {
	svc, err := NewService(store, cache)
	if err != nil {
		return nil, err
	}
	return &Module{svc: svc, store: store}, nil
}

func (m *Module) Name() string                          { return "dict" }
func (m *Module) Init(context.Context) error            { return nil }
func (m *Module) Start(context.Context) error           { return nil }
func (m *Module) Stop(context.Context) error            { return nil }
func (m *Module) HealthCheck(ctx context.Context) error { return m.store.Ping(ctx) }
func (m *Module) Service() *Service                     { return m.svc }

// RegisterRoutes 挂载已登录用户字典查询接口 GET /api/v1/dict/{type_code}/items。
func (m *Module) RegisterRoutes(router httpserver.Router, authMW httpserver.Middleware) {
	grp := router.Group("/api/v1/dict", authMW)
	grp.HandleFunc("GET /{type_code}/items", func(w http.ResponseWriter, r *http.Request) {
		items, err := m.svc.ListItemsByType(r.Context(), r.PathValue("type_code"))
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	})
}

// RegisterAdminRoutes 挂载字典类型与字典项管理路由。
func (m *Module) RegisterAdminRoutes(router httpserver.Router, authMW httpserver.Middleware, requirePerm PermissionGuard) {
	admin := router.Group("/api/v1/admin/dict", authMW)
	wrap := func(perm string) httpserver.Router {
		if requirePerm != nil {
			return admin.Group("", requirePerm(perm))
		}
		return admin
	}

	wrap("tenon:dict:read").HandleFunc("GET /types", func(w http.ResponseWriter, r *http.Request) {
		types, err := m.svc.ListTypes(r.Context())
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": types})
	})
	wrap("tenon:dict:create").HandleFunc("POST /types", func(w http.ResponseWriter, r *http.Request) {
		var in CreateTypeInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			httpserver.WriteError(w, errx.BadRequest("DICT_BAD_REQUEST", "请求体格式错误"))
			return
		}
		t, err := m.svc.CreateType(r.Context(), in)
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, t)
	})
	wrap("tenon:dict:read").HandleFunc("GET /types/{code}/items", func(w http.ResponseWriter, r *http.Request) {
		items, err := m.svc.ListAllItemsByType(r.Context(), r.PathValue("code"))
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	})
	wrap("tenon:dict:delete").HandleFunc("DELETE /types/{code}", func(w http.ResponseWriter, r *http.Request) {
		if err := m.svc.DeleteType(r.Context(), r.PathValue("code")); err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
	wrap("tenon:dict:create").HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		var in CreateItemInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			httpserver.WriteError(w, errx.BadRequest("DICT_BAD_REQUEST", "请求体格式错误"))
			return
		}
		item, err := m.svc.CreateItem(r.Context(), in)
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, item)
	})
	wrap("tenon:dict:update").HandleFunc("PUT /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in UpdateItemInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			httpserver.WriteError(w, errx.BadRequest("DICT_BAD_REQUEST", "请求体格式错误"))
			return
		}
		item, err := m.svc.UpdateItem(r.Context(), r.PathValue("id"), in)
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, item)
	})
	wrap("tenon:dict:delete").HandleFunc("DELETE /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := m.svc.DeleteItem(r.Context(), r.PathValue("id")); err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
}

func newHexID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
