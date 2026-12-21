// Package authorization 提供 Tenon 的 RBAC 授权业务域模块（PermissionRegistry、super_admin、policyVersion 热同步）。
package authorization

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	vk "github.com/valkey-io/valkey-go"
)

// Options 定义 authorization 模块装配参数。
type Options struct {
	ValkeyKeyPrefix string
	CacheTTL        time.Duration
	Registry        *PermissionRegistry
	OrgScopeReader  OrgScopeReader
}

// Module 是受 tenon.App 托管的授权业务域模块，实现 tenon.Module 与 tenon.HealthChecker。
type Module struct {
	svc   *Service
	cache AuthzCache
}

// New 使用 PostgreSQL 连接池与 Valkey DB0 客户端显式装配 authorization 模块。
func New(pool *pgxpool.Pool, valkeyClient vk.Client, opts Options) (*Module, error) {
	if pool == nil || valkeyClient == nil {
		return nil, errors.New("authorization: postgres pool and valkey client are required")
	}
	store, err := NewPostgresAuthzStore(pool)
	if err != nil {
		return nil, err
	}
	cache, err := NewValkeyAuthzCache(valkeyClient, opts.ValkeyKeyPrefix, opts.CacheTTL)
	if err != nil {
		return nil, err
	}
	return NewWithStores(store, cache, opts)
}

// NewWithStores 允许通过自定义存储与缓存接口装配模块（便于离线单元测试）。
func NewWithStores(store AuthzStore, cache AuthzCache, opts Options) (*Module, error) {
	svc, err := NewService(store, cache, opts.OrgScopeReader, opts.Registry)
	if err != nil {
		return nil, err
	}
	return &Module{svc: svc, cache: cache}, nil
}

// Name 实现 tenon.Module 接口。
func (m *Module) Name() string { return "authorization" }

// Init 实现 tenon.Module 接口。
func (m *Module) Init(context.Context) error { return nil }

// Start 同步权限点注册表、确保 super_admin 存在并校验 Valkey 控制面。
func (m *Module) Start(ctx context.Context) error {
	return m.svc.Start(ctx)
}

// Stop 实现 tenon.Module 接口。
func (m *Module) Stop(context.Context) error { return nil }

// HealthCheck 实现 tenon.HealthChecker 接口。
func (m *Module) HealthCheck(ctx context.Context) error {
	return m.cache.EnsureControl(ctx)
}

// Service 返回授权领域服务。
func (m *Module) Service() *Service { return m.svc }

// HasPermission 判断用户是否拥有指定权限码。
func (m *Module) HasPermission(ctx context.Context, userID, permission string) (bool, error) {
	return m.svc.HasPermission(ctx, userID, permission)
}

// InvalidateUsers 失效指定用户的授权缓存。
func (m *Module) InvalidateUsers(ctx context.Context, userIDs ...string) error {
	return m.svc.InvalidateUsers(ctx, userIDs...)
}
