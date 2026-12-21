// Package organization 提供 Tenon 的统一组织架构树与多组织成员归属管理业务域模块。
package organization

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Options 定义 organization 模块装配参数。
type Options struct {
	AuthzInvalidator AuthzInvalidator
}

// Module 是受 tenon.App 托管的组织架构业务域模块，实现 tenon.Module 与 tenon.HealthChecker。
type Module struct {
	svc   *Service
	store OrgStore
}

// New 使用 PostgreSQL 连接池显式装配 organization 模块。
func New(pool *pgxpool.Pool, opts Options) (*Module, error) {
	if pool == nil {
		return nil, errors.New("organization: postgres pool is required")
	}
	store, err := NewPostgresOrgStore(pool)
	if err != nil {
		return nil, err
	}
	return NewWithStore(store, opts)
}

// NewWithStore 允许通过自定义存储接口装配模块（便于离线单元测试）。
func NewWithStore(store OrgStore, opts Options) (*Module, error) {
	svc, err := NewService(store, opts.AuthzInvalidator)
	if err != nil {
		return nil, err
	}
	return &Module{svc: svc, store: store}, nil
}

// Name 实现 tenon.Module 接口。
func (m *Module) Name() string { return "organization" }

// Init 实现 tenon.Module 接口。
func (m *Module) Init(context.Context) error { return nil }

// Start 实现 tenon.Module 接口。
func (m *Module) Start(context.Context) error { return nil }

// Stop 实现 tenon.Module 接口。
func (m *Module) Stop(context.Context) error { return nil }

// HealthCheck 实现 tenon.HealthChecker 接口。
func (m *Module) HealthCheck(ctx context.Context) error {
	return m.store.Ping(ctx)
}

// Service 返回组织领域服务（同时满足 authorization.OrgScopeReader）。
func (m *Module) Service() *Service { return m.svc }
