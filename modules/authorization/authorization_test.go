package authorization

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/httpserver"
)

type memAuthzStore struct {
	mu          sync.Mutex
	loadCount   int
	roles       map[string]Role
	userRoles   map[string][]string // userID -> []roleCode
	rolePerms   map[string][]string // roleID -> []permCode
	syncedPerms []PermissionDefinition
}

func newMemAuthzStore() *memAuthzStore {
	return &memAuthzStore{
		roles:     make(map[string]Role),
		userRoles: make(map[string][]string),
		rolePerms: make(map[string][]string),
	}
}

func (s *memAuthzStore) SyncPermissions(_ context.Context, defs []PermissionDefinition, _ time.Time) error {
	s.mu.Lock()
	s.syncedPerms = append([]PermissionDefinition(nil), defs...)
	s.mu.Unlock()
	return nil
}

func (s *memAuthzStore) EnsureSuperAdminRole(_ context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roles["rol_super"] = Role{ID: "00000000000000000000000000000001", RoleID: "rol_super", Code: SuperAdminRoleCode, Name: "超级管理员", IsSystem: true, Status: "active", CreatedAt: now, UpdatedAt: now}
	return nil
}

func (s *memAuthzStore) LoadUserRolesAndPermissions(_ context.Context, userID string) ([]string, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadCount++
	roleIDs := s.userRoles[userID]
	var roleCodes []string
	var perms []string
	for _, rid := range roleIDs {
		if r, ok := s.roles[rid]; ok && r.Status == "active" {
			roleCodes = append(roleCodes, r.Code)
			perms = append(perms, s.rolePerms[rid]...)
		}
	}
	return roleCodes, perms, nil
}

func (s *memAuthzStore) CreateRole(_ context.Context, role Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roles[role.RoleID] = role
	return nil
}

func (s *memAuthzStore) ListRoles(_ context.Context) ([]Role, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Role, 0, len(s.roles))
	for _, r := range s.roles {
		out = append(out, r)
	}
	return out, nil
}

func (s *memAuthzStore) GetRoleByID(_ context.Context, roleID string) (Role, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[roleID]
	if !ok {
		return Role{}, ErrRoleNotFound
	}
	return r, nil
}

func (s *memAuthzStore) UpdateRole(_ context.Context, role Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.roles[role.RoleID]; !ok {
		return ErrRoleNotFound
	}
	s.roles[role.RoleID] = role
	return nil
}

func (s *memAuthzStore) DeleteRole(_ context.Context, roleID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[roleID]
	if !ok {
		return ErrRoleNotFound
	}
	if r.IsSystem {
		return ErrSystemRoleProtected
	}
	delete(s.roles, roleID)
	delete(s.rolePerms, roleID)
	for uid, rids := range s.userRoles {
		var kept []string
		for _, id := range rids {
			if id != roleID {
				kept = append(kept, id)
			}
		}
		s.userRoles[uid] = kept
	}
	return nil
}

func (s *memAuthzStore) ListRolePermissions(_ context.Context, roleID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.roles[roleID]; !ok {
		return nil, ErrRoleNotFound
	}
	return append([]string(nil), s.rolePerms[roleID]...), nil
}

func (s *memAuthzStore) SetRolePermissions(_ context.Context, roleID string, permCodes []string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.roles[roleID]; !ok {
		return ErrRoleNotFound
	}
	s.rolePerms[roleID] = append([]string(nil), permCodes...)
	return nil
}

func (s *memAuthzStore) AssignUserRoles(_ context.Context, userID string, roleIDs []string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.userRoles[userID] = append([]string(nil), roleIDs...)
	return nil
}

type memAuthzCache struct {
	mu            sync.Mutex
	policyVersion int64
	policyState   string
	unavailable   bool
	entries       map[string]AuthzContext
}

func newMemAuthzCache() *memAuthzCache {
	return &memAuthzCache{
		policyVersion: 1,
		policyState:   "ready",
		entries:       make(map[string]AuthzContext),
	}
}

func (c *memAuthzCache) EnsureControl(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unavailable {
		return ErrAuthzStoreUnavailable
	}
	if c.policyState == "updating" {
		return ErrAuthPolicyUpdating
	}
	return nil
}

func (c *memAuthzCache) GetAuthz(_ context.Context, userID string) (AuthzContext, int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unavailable {
		return AuthzContext{}, 0, false, ErrAuthzStoreUnavailable
	}
	if c.policyState == "updating" {
		return AuthzContext{}, 0, false, ErrAuthPolicyUpdating
	}
	az, ok := c.entries[userID]
	if !ok || az.PolicyVersion != c.policyVersion {
		return AuthzContext{}, c.policyVersion, false, nil
	}
	return az, c.policyVersion, true, nil
}

func (c *memAuthzCache) SetAuthz(_ context.Context, userID string, az AuthzContext) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[userID] = az
	return nil
}

func (c *memAuthzCache) InvalidateUsers(_ context.Context, userIDs ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, uid := range userIDs {
		delete(c.entries, uid)
	}
	return nil
}

func (c *memAuthzCache) BumpPolicyVersion(context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.policyVersion++
	c.policyState = "ready"
	return c.policyVersion, nil
}

func TestPermissionRegistryValidation(t *testing.T) {
	reg := NewPermissionRegistry()
	if err := reg.Register(AdminPermissions()...); err != nil {
		t.Fatalf("Register AdminPermissions failed: %v", err)
	}
	if err := reg.Register(PermissionDefinition{Code: "badcode", Module: "authz", PermType: "api", Name: "x"}); !errors.Is(err, ErrInvalidPermission) {
		t.Fatalf("expected ErrInvalidPermission, got %v", err)
	}
	if err := reg.Register(AdminPermissions()[0]); !errors.Is(err, ErrInvalidPermission) {
		t.Fatalf("expected duplicate error, got %v", err)
	}
}

func TestAuthorizationSuperAdminCacheHitAndPolicyVersionSync(t *testing.T) {
	reg := NewPermissionRegistry()
	_ = reg.Register(AdminPermissions()...)

	store := newMemAuthzStore()
	cache := newMemAuthzCache()
	mod, err := NewWithStores(store, cache, Options{Registry: reg})
	if err != nil {
		t.Fatalf("NewWithStores failed: %v", err)
	}
	var _ tenon.Module = mod
	var _ tenon.HealthChecker = mod

	ctx := context.Background()
	if err := mod.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// 1. super_admin 自动放行任意权限
	_ = mod.Service().AssignUserRoles(ctx, "usr_admin", []string{"rol_super"})
	allowed, err := mod.HasPermission(ctx, "usr_admin", "tenon:any:action")
	if err != nil || !allowed {
		t.Fatalf("expected super_admin allowed, got allowed=%v err=%v", allowed, err)
	}

	// 2. 普通角色首次回源 PG 后写入 Valkey，二次鉴权绝不查 PG
	role, err := mod.Service().CreateRole(ctx, "operator", "运维员", "")
	if err != nil {
		t.Fatalf("CreateRole failed: %v", err)
	}
	_ = mod.Service().SetRolePermissions(ctx, role.RoleID, []string{"tenon:role:read"})
	_ = mod.Service().AssignUserRoles(ctx, "usr_op", []string{role.RoleID})

	allowed, err = mod.HasPermission(ctx, "usr_op", "tenon:role:read")
	if err != nil || !allowed {
		t.Fatalf("expected operator allowed, got allowed=%v err=%v", allowed, err)
	}
	loadsAfterFirst := store.loadCount
	allowed, err = mod.HasPermission(ctx, "usr_op", "tenon:role:read")
	if err != nil || !allowed || store.loadCount != loadsAfterFirst {
		t.Fatalf("expected cache hit without PG load: allowed=%v err=%v loads=%d", allowed, err, store.loadCount)
	}

	// 3. 更新角色权限后 policyVersion 递增，旧缓存立即热失效
	_ = mod.Service().SetRolePermissions(ctx, role.RoleID, []string{"tenon:permission:read"})
	allowed, err = mod.HasPermission(ctx, "usr_op", "tenon:role:read")
	if err != nil || allowed {
		t.Fatalf("expected revoked permission after policyVersion bump, got allowed=%v err=%v", allowed, err)
	}

	// 4. policyState=updating 时必须返回 503 绝不放行
	cache.mu.Lock()
	cache.policyState = "updating"
	cache.mu.Unlock()
	if _, err := mod.HasPermission(ctx, "usr_admin", "tenon:role:read"); !errors.Is(err, ErrAuthPolicyUpdating) {
		t.Fatalf("expected ErrAuthPolicyUpdating, got %v", err)
	}
}

func TestAuthorizationHTTPMiddleware(t *testing.T) {
	store := newMemAuthzStore()
	cache := newMemAuthzCache()
	mod, _ := NewWithStores(store, cache, Options{})
	_ = mod.Start(context.Background())

	srv := httpserver.New()
	userExtractor := func(ctx context.Context) (string, bool) {
		uid, ok := ctx.Value("uid").(string)
		return uid, ok
	}
	srv.Router().Group("/api/v1", mod.RequirePermission(userExtractor, "tenon:role:read")).
		HandleFunc("GET /secret", func(w http.ResponseWriter, _ *http.Request) {
			httpserver.WriteJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		})

	// 未登录 -> 401
	rec401 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec401, httptest.NewRequest(http.MethodGet, "/api/v1/secret", nil))
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec401.Code)
	}

	// 已登录无权限 -> 403
	req403 := httptest.NewRequest(http.MethodGet, "/api/v1/secret", nil)
	req403 = req403.WithContext(context.WithValue(req403.Context(), "uid", "usr_guest"))
	rec403 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec403.Code)
	}
}

func TestAuthorizationRoleCRUDAndSystemRoleProtection(t *testing.T) {
	store := newMemAuthzStore()
	cache := newMemAuthzCache()
	mod, _ := NewWithStores(store, cache, Options{})
	ctx := context.Background()
	_ = mod.Start(ctx)
	_ = mod.Service().AssignUserRoles(ctx, "usr_super", []string{"rol_super"})

	srv := httpserver.New()
	noopAuth := func(next http.Handler) http.Handler { return next }
	extractSuper := func(context.Context) (string, bool) { return "usr_super", true }
	mod.RegisterAdminRoutes(srv.Router(), noopAuth, extractSuper)

	// 1. 禁止删除系统内置角色 super_admin
	delSysRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delSysRec, httptest.NewRequest(http.MethodDelete, "/api/v1/admin/authz/roles/rol_super", nil))
	if delSysRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting system role, got %d body=%s", delSysRec.Code, delSysRec.Body.String())
	}

	// 2. 创建自定义角色、配置权限并查询权限列表
	role, err := mod.Service().CreateRole(ctx, "auditor", "审计员", "只读审计")
	if err != nil {
		t.Fatalf("CreateRole failed: %v", err)
	}
	_ = mod.Service().SetRolePermissions(ctx, role.RoleID, []string{"tenon:audit:read", "tenon:role:read"})

	getPermsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getPermsRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/authz/roles/"+role.RoleID+"/permissions", nil))
	if getPermsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 get role permissions, got %d body=%s", getPermsRec.Code, getPermsRec.Body.String())
	}
	var permsResp struct {
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal(getPermsRec.Body.Bytes(), &permsResp); err != nil || len(permsResp.Permissions) != 2 {
		t.Fatalf("unexpected role permissions response: %+v err=%v", permsResp, err)
	}

	// 3. 编辑自定义角色名称与描述
	updRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(updRec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/authz/roles/"+role.RoleID, strings.NewReader(`{"name":"高级审计员","description":"更新描述"}`)))
	if updRec.Code != http.StatusOK {
		t.Fatalf("expected 200 update role, got %d body=%s", updRec.Code, updRec.Body.String())
	}

	// 4. 删除自定义角色应成功并清理权限与用户绑定
	_ = mod.Service().AssignUserRoles(ctx, "usr_auditor", []string{role.RoleID})
	delRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/v1/admin/authz/roles/"+role.RoleID, nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete custom role, got %d body=%s", delRec.Code, delRec.Body.String())
	}
	if _, err := mod.Service().ListRolePermissions(ctx, role.RoleID); !errors.Is(err, ErrRoleNotFound) {
		t.Fatalf("expected ErrRoleNotFound after deletion, got %v", err)
	}
}
