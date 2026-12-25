// Package identity 提供 Tenon 的认证与用户管理业务域模块（Opaque Token ka1./kr1. + Valkey DB0 Lua + Argon2id）。
package identity

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	vk "github.com/valkey-io/valkey-go"
)

// Options 定义 identity 模块装配参数。
type Options struct {
	Policy              Policy
	ValkeyKeyPrefix     string
	AuthzViewer         AuthzViewer
	EnableRefreshCookie bool
	RefreshCookieName   string
	RefreshCookieSecure bool
	RefreshCookiePath   string
}

// Module 是受 tenon.App 托管的认证业务域模块，实现 tenon.Module 与 tenon.HealthChecker。
type Module struct {
	svc                 *Service
	sessions            SessionStore
	authzViewer         AuthzViewer
	enableRefreshCookie bool
	refreshCookieName   string
	refreshCookieSecure bool
	refreshCookiePath   string
}

// New 使用 PostgreSQL 连接池与 Valkey DB0 客户端显式装配 identity 模块。
func New(pool *pgxpool.Pool, valkeyClient vk.Client, opts Options) (*Module, error) {
	if pool == nil || valkeyClient == nil {
		return nil, errors.New("identity: postgres pool and valkey client are required")
	}
	userStore, err := NewPostgresUserStore(pool)
	if err != nil {
		return nil, err
	}
	sessionStore, err := NewValkeySessionStore(valkeyClient, opts.ValkeyKeyPrefix)
	if err != nil {
		return nil, err
	}
	return NewWithStores(userStore, sessionStore, opts)
}

// NewWithStores 允许通过自定义存储接口装配模块（便于离线单元测试）。
func NewWithStores(users UserStore, sessions SessionStore, opts Options) (*Module, error) {
	svc, err := NewService(users, sessions, opts.Policy)
	if err != nil {
		return nil, err
	}
	cookieName := opts.RefreshCookieName
	if cookieName == "" {
		cookieName = "tenon_refresh_token"
	}
	cookiePath := opts.RefreshCookiePath
	if cookiePath == "" {
		cookiePath = "/api/v1/auth"
	}
	return &Module{
		svc:                 svc,
		sessions:            sessions,
		authzViewer:         opts.AuthzViewer,
		enableRefreshCookie: opts.EnableRefreshCookie,
		refreshCookieName:   cookieName,
		refreshCookieSecure: opts.RefreshCookieSecure,
		refreshCookiePath:   cookiePath,
	}, nil
}

// Name 实现 tenon.Module 接口。
func (m *Module) Name() string { return "identity" }

// Init 实现 tenon.Module 接口。
func (m *Module) Init(context.Context) error { return nil }

// Start 初始化并验证 Valkey DB0 `{auth}:control` 状态。
func (m *Module) Start(ctx context.Context) error {
	return m.sessions.EnsureControl(ctx)
}

// Stop 实现 tenon.Module 接口。
func (m *Module) Stop(context.Context) error { return nil }

// HealthCheck 实现 tenon.HealthChecker 接口。
func (m *Module) HealthCheck(ctx context.Context) error {
	return m.sessions.EnsureControl(ctx)
}

// Service 返回领域服务实例供上层编排调用。
func (m *Module) Service() *Service { return m.svc }
