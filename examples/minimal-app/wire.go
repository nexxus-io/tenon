package main

import (
	"context"
	"net/http"
	"sync"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/event"
	"github.com/nexxus-io/tenon/httpserver"
	"github.com/nexxus-io/tenon/modules/audit"
	"github.com/nexxus-io/tenon/modules/authorization"
	"github.com/nexxus-io/tenon/modules/dict"
	"github.com/nexxus-io/tenon/modules/identity"
	"github.com/nexxus-io/tenon/modules/navigation"
	"github.com/nexxus-io/tenon/modules/organization"
)

// AppDeps 汇聚组合根装配所需的全部存储与可选基础模块。
// 生产环境由 main.go 传入真实 Postgres/Valkey 存储；端到端单测传入内存桩实现。
type AppDeps struct {
	AppName        string
	HTTPServerOpts []httpserver.Option
	ExtraModules   []tenon.Module

	UserStore    identity.UserStore
	SessionStore identity.SessionStore
	AuthzStore   authorization.AuthzStore
	AuthzCache   authorization.AuthzCache
	OrgStore     organization.OrgStore
	MenuStore    navigation.MenuStore
	AuditStore   audit.EventStore
	DictStore    dict.DictStore
	DictCache    dict.DictCache
}

// AppBundle 暴露装配完成的应用容器、HTTP 服务与各业务域模块实例。
type AppBundle struct {
	App    *tenon.App
	Server *httpserver.StdServer
	Bus    *event.InMemoryBus

	Identity     *identity.Module
	Authz        *authorization.Module
	Organization *organization.Module
	Navigation   *navigation.Module
	Audit        *audit.Module
	Dict         *dict.Module
}

// BuildApp 作为组合根显式装配全部 6 个通用业务域模块、进程内事件总线与 HTTP 服务。
func BuildApp(deps AppDeps) (*AppBundle, error) {
	appName := deps.AppName
	if appName == "" {
		appName = "tenon-minimal-app"
	}

	bus := event.NewInMemoryBus()
	lazyInvalidator := &lazyAuthzInvalidator{}

	// 1. 组织架构模块（注入延迟绑定的授权缓存失效器，保持零循环依赖）
	orgMod, err := organization.NewWithStore(deps.OrgStore, organization.Options{
		AuthzInvalidator: lazyInvalidator,
	})
	if err != nil {
		return nil, err
	}

	// 2. RBAC 授权模块（注册内置权限点并注入组织范围读取器）
	reg := authorization.NewPermissionRegistry()
	if err := reg.Register(authorization.AdminPermissions()...); err != nil {
		return nil, err
	}
	authzMod, err := authorization.NewWithStores(deps.AuthzStore, deps.AuthzCache, authorization.Options{
		Registry:       reg,
		OrgScopeReader: orgMod.Service(),
	})
	if err != nil {
		return nil, err
	}
	lazyInvalidator.Bind(authzMod)

	// 3. 认证与用户模块（注入只读 AuthzViewer 桥接 /api/v1/auth/permissions）
	idMod, err := identity.NewWithStores(deps.UserStore, deps.SessionStore, identity.Options{
		Policy:      identity.DefaultPolicy(),
		AuthzViewer: authzViewerAdapter{mod: authzMod},
	})
	if err != nil {
		return nil, err
	}

	// 4. 工作台动态菜单模块（注入权限解析器桥接 /api/v1/navigation/menus/me）
	navMod, err := navigation.NewWithStore(deps.MenuStore, navigation.Options{
		PermissionResolver: permResolverAdapter{mod: authzMod},
	})
	if err != nil {
		return nil, err
	}

	// 5. 系统审计模块（对接进程内事件总线）
	auditMod, err := audit.NewWithStore(deps.AuditStore, audit.Options{
		Publisher: bus,
	})
	if err != nil {
		return nil, err
	}

	// 6. 系统字典模块（对接 DB1 缓存）
	dictMod, err := dict.NewWithStores(deps.DictStore, deps.DictCache)
	if err != nil {
		return nil, err
	}

	// 7. 标准库 HTTP 服务与 tenon.App 托管容器
	srv := httpserver.New(deps.HTTPServerOpts...)

	modules := make([]tenon.Module, 0, len(deps.ExtraModules)+7)
	modules = append(modules, deps.ExtraModules...)
	modules = append(modules, orgMod, authzMod, idMod, navMod, auditMod, dictMod, srv)

	app := tenon.NewApp(
		tenon.WithName(appName),
		tenon.WithModules(modules...),
	)

	// 8. 显式挂载路由与认证/权限中间件
	authMW := idMod.RequireAuth()
	permGuard := func(perm string) httpserver.Middleware {
		return authzMod.RequirePermission(identity.UserIDFromContext, perm)
	}

	srv.Router().HandleFunc("GET /healthz", httpserver.HealthHandler(app.HealthCheck))
	srv.Router().HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"service": appName, "status": "ok"})
	})

	idMod.RegisterRoutes(srv.Router())
	authzMod.RegisterAdminRoutes(srv.Router(), authMW, identity.UserIDFromContext)
	orgMod.RegisterAdminRoutes(srv.Router(), authMW, permGuard)
	navMod.RegisterRoutes(srv.Router(), authMW, identity.UserIDFromContext)
	navMod.RegisterAdminRoutes(srv.Router(), authMW, permGuard)
	auditMod.RegisterRoutes(srv.Router(), authMW, permGuard)
	dictMod.RegisterRoutes(srv.Router(), authMW)
	dictMod.RegisterAdminRoutes(srv.Router(), authMW, permGuard)

	return &AppBundle{
		App:          app,
		Server:       srv,
		Bus:          bus,
		Identity:     idMod,
		Authz:        authzMod,
		Organization: orgMod,
		Navigation:   navMod,
		Audit:        auditMod,
		Dict:         dictMod,
	}, nil
}

// authzViewerAdapter 将 authorization.Module 适配为 identity.AuthzViewer。
type authzViewerAdapter struct {
	mod *authorization.Module
}

func (a authzViewerAdapter) ViewAuthz(ctx context.Context, userID string) (identity.AuthzSnapshot, error) {
	az, err := a.mod.Service().ResolveAuthz(ctx, userID)
	if err != nil {
		return identity.AuthzSnapshot{}, err
	}
	return identity.AuthzSnapshot{
		Roles:         az.Roles,
		Permissions:   az.Permissions,
		OrgIDs:        az.OrgIDs,
		PrimaryOrgID:  az.PrimaryOrgID,
		IsSuperAdmin:  az.IsSuperAdmin,
		PolicyVersion: az.PolicyVersion,
	}, nil
}

// permResolverAdapter 将 authorization.Module 适配为 navigation.PermissionResolver。
type permResolverAdapter struct {
	mod *authorization.Module
}

func (p permResolverAdapter) ResolveUserPermissions(ctx context.Context, userID string) ([]string, bool, error) {
	az, err := p.mod.Service().ResolveAuthz(ctx, userID)
	if err != nil {
		return nil, false, err
	}
	return az.Permissions, az.IsSuperAdmin, nil
}

// lazyAuthzInvalidator 用于在显式装配阶段打破 organization 与 authorization 的初始化先后顺序。
type lazyAuthzInvalidator struct {
	mu     sync.RWMutex
	target organization.AuthzInvalidator
}

func (l *lazyAuthzInvalidator) Bind(target organization.AuthzInvalidator) {
	l.mu.Lock()
	l.target = target
	l.mu.Unlock()
}

func (l *lazyAuthzInvalidator) InvalidateUsers(ctx context.Context, userIDs ...string) error {
	l.mu.RLock()
	t := l.target
	l.mu.RUnlock()
	if t == nil {
		return nil
	}
	return t.InvalidateUsers(ctx, userIDs...)
}
