package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/httpserver"
	"github.com/nexxus-io/tenon/modules/audit"
	"github.com/nexxus-io/tenon/modules/authorization"
	"github.com/nexxus-io/tenon/modules/dict"
	"github.com/nexxus-io/tenon/modules/identity"
	"github.com/nexxus-io/tenon/modules/navigation"
	"github.com/nexxus-io/tenon/modules/organization"
)

// --- 离线端到端集成测试用内存 Listener 与存储桩 ---

type nopAddr struct{}

func (nopAddr) Network() string { return "pipe" }
func (nopAddr) String() string  { return "pipe://e2e" }

type memListener struct {
	closed chan struct{}
	once   sync.Once
}

func newMemListener() *memListener          { return &memListener{closed: make(chan struct{})} }
func (l *memListener) Accept() (net.Conn, error) { <-l.closed; return nil, net.ErrClosed }
func (l *memListener) Close() error         { l.once.Do(func() { close(l.closed) }); return nil }
func (l *memListener) Addr() net.Addr       { return nopAddr{} }

type e2eUserStore struct {
	mu    sync.Mutex
	users map[string]identity.User
}

func (s *e2eUserStore) FindByLogin(_ context.Context, acc string) (identity.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if u.Username == acc {
			return u, nil
		}
	}
	return identity.User{}, identity.ErrUserNotFound
}
func (s *e2eUserStore) FindByUserID(_ context.Context, uid string) (identity.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[uid]
	if !ok {
		return identity.User{}, identity.ErrUserNotFound
	}
	return u, nil
}
func (s *e2eUserStore) CreateUser(_ context.Context, u identity.User) error {
	s.mu.Lock()
	s.users[u.UserID] = u
	s.mu.Unlock()
	return nil
}
func (s *e2eUserStore) UpdatePassword(context.Context, string, string, bool, time.Time) error {
	return nil
}
func (s *e2eUserStore) UpdateLastLogin(context.Context, string, time.Time) error { return nil }
func (s *e2eUserStore) SetStatus(context.Context, string, string, time.Time) error {
	return nil
}
func (s *e2eUserStore) ListUsers(context.Context, identity.ListUsersQuery) ([]identity.User, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]identity.User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u)
	}
	return out, int64(len(out)), nil
}
func (s *e2eUserStore) UpdateUser(_ context.Context, u identity.User) error {
	s.mu.Lock()
	s.users[u.UserID] = u
	s.mu.Unlock()
	return nil
}
func (s *e2eUserStore) AppendLoginLog(context.Context, identity.LoginLog) error { return nil }

type e2eSessionStore struct {
	mu       sync.Mutex
	sessions map[string]identity.CreateSessionInput
}

func (s *e2eSessionStore) EnsureControl(context.Context) error { return nil }
func (s *e2eSessionStore) CreateSession(_ context.Context, in identity.CreateSessionInput) error {
	s.mu.Lock()
	s.sessions[in.SessionID] = in
	s.mu.Unlock()
	return nil
}
func (s *e2eSessionStore) Authenticate(_ context.Context, sid, hash string, now time.Time) (identity.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sid]
	if !ok || !identity.EqualHash(sess.AccessHash, hash) || now.After(sess.AccessExp) {
		return identity.Principal{}, identity.ErrInvalidToken
	}
	return identity.Principal{UserID: sess.UserID, Username: sess.Username, SessionID: sid}, nil
}
func (s *e2eSessionStore) RotateRefresh(context.Context, identity.RotateRefreshInput) (identity.Principal, error) {
	return identity.Principal{}, identity.ErrInvalidToken
}
func (s *e2eSessionStore) RevokeSession(_ context.Context, _, sid string) error {
	s.mu.Lock()
	delete(s.sessions, sid)
	s.mu.Unlock()
	return nil
}
func (s *e2eSessionStore) RevokeAllSessions(context.Context, string) error        { return nil }
func (s *e2eSessionStore) SetUserEnabled(context.Context, string, bool) error     { return nil }
func (s *e2eSessionStore) CheckLoginLocked(context.Context, string, int) (bool, error) {
	return false, nil
}
func (s *e2eSessionStore) RecordLoginFailure(context.Context, string, time.Duration) (int, error) {
	return 1, nil
}
func (s *e2eSessionStore) ClearLoginFailure(context.Context, string) error { return nil }

type e2eAuthzStore struct {
	mu        sync.Mutex
	roles     map[string]authorization.Role
	userRoles map[string][]string
	rolePerms map[string][]string
}

func (s *e2eAuthzStore) SyncPermissions(context.Context, []authorization.PermissionDefinition, time.Time) error {
	return nil
}
func (s *e2eAuthzStore) EnsureSuperAdminRole(_ context.Context, now time.Time) error {
	s.mu.Lock()
	s.roles["rol_super"] = authorization.Role{
		ID: "00000000000000000000000000000001", RoleID: "rol_super",
		Code: authorization.SuperAdminRoleCode, Name: "超级管理员",
		IsSystem: true, Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	s.mu.Unlock()
	return nil
}
func (s *e2eAuthzStore) LoadUserRolesAndPermissions(_ context.Context, uid string) ([]string, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var roles, perms []string
	for _, rid := range s.userRoles[uid] {
		if r, ok := s.roles[rid]; ok {
			roles = append(roles, r.Code)
			perms = append(perms, s.rolePerms[rid]...)
		}
	}
	return roles, perms, nil
}
func (s *e2eAuthzStore) CreateRole(_ context.Context, r authorization.Role) error {
	s.mu.Lock()
	s.roles[r.RoleID] = r
	s.mu.Unlock()
	return nil
}
func (s *e2eAuthzStore) GetRoleByID(_ context.Context, rid string) (authorization.Role, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[rid]
	if !ok {
		return authorization.Role{}, authorization.ErrRoleNotFound
	}
	return r, nil
}
func (s *e2eAuthzStore) UpdateRole(_ context.Context, r authorization.Role) error {
	s.mu.Lock()
	s.roles[r.RoleID] = r
	s.mu.Unlock()
	return nil
}
func (s *e2eAuthzStore) DeleteRole(_ context.Context, rid string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[rid]
	if !ok {
		return authorization.ErrRoleNotFound
	}
	if r.IsSystem {
		return authorization.ErrSystemRoleProtected
	}
	delete(s.roles, rid)
	delete(s.rolePerms, rid)
	return nil
}
func (s *e2eAuthzStore) ListRolePermissions(_ context.Context, rid string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rolePerms[rid]...), nil
}
func (s *e2eAuthzStore) ListRoles(context.Context) ([]authorization.Role, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]authorization.Role, 0, len(s.roles))
	for _, r := range s.roles {
		out = append(out, r)
	}
	return out, nil
}
func (s *e2eAuthzStore) SetRolePermissions(_ context.Context, rid string, perms []string, _ time.Time) error {
	s.mu.Lock()
	s.rolePerms[rid] = append([]string(nil), perms...)
	s.mu.Unlock()
	return nil
}
func (s *e2eAuthzStore) AssignUserRoles(_ context.Context, uid string, rids []string, _ time.Time) error {
	s.mu.Lock()
	s.userRoles[uid] = append([]string(nil), rids...)
	s.mu.Unlock()
	return nil
}

type e2eAuthzCache struct {
	mu      sync.Mutex
	ver     int64
	entries map[string]authorization.AuthzContext
}

func (c *e2eAuthzCache) EnsureControl(context.Context) error { return nil }
func (c *e2eAuthzCache) GetAuthz(_ context.Context, uid string) (authorization.AuthzContext, int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	az, ok := c.entries[uid]
	if !ok || az.PolicyVersion != c.ver {
		return authorization.AuthzContext{}, c.ver, false, nil
	}
	return az, c.ver, true, nil
}
func (c *e2eAuthzCache) SetAuthz(_ context.Context, uid string, az authorization.AuthzContext) error {
	c.mu.Lock()
	c.entries[uid] = az
	c.mu.Unlock()
	return nil
}
func (c *e2eAuthzCache) InvalidateUsers(_ context.Context, uids ...string) error {
	c.mu.Lock()
	for _, u := range uids {
		delete(c.entries, u)
	}
	c.mu.Unlock()
	return nil
}
func (c *e2eAuthzCache) BumpPolicyVersion(context.Context) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ver++
	return c.ver, nil
}

type e2eOrgStore struct {
	mu          sync.Mutex
	orgs        map[string]organization.Organization
	memberships []organization.Membership
}

func (s *e2eOrgStore) Ping(context.Context) error { return nil }
func (s *e2eOrgStore) CreateOrg(_ context.Context, o organization.Organization) error {
	s.mu.Lock()
	s.orgs[o.ID] = o
	s.mu.Unlock()
	return nil
}
func (s *e2eOrgStore) GetOrgByID(_ context.Context, id string) (organization.Organization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orgs[id]
	if !ok {
		return organization.Organization{}, organization.ErrOrganizationNotFound
	}
	return o, nil
}
func (s *e2eOrgStore) GetOrgByOrgID(_ context.Context, oid string) (organization.Organization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.orgs {
		if o.OrgID == oid {
			return o, nil
		}
	}
	return organization.Organization{}, organization.ErrOrganizationNotFound
}
func (s *e2eOrgStore) ListOrgs(context.Context) ([]organization.Organization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]organization.Organization, 0, len(s.orgs))
	for _, o := range s.orgs {
		out = append(out, o)
	}
	return out, nil
}
func (s *e2eOrgStore) ListSubtreeOrgIDs(_ context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, o := range s.orgs {
		if strings.HasPrefix(o.Path, prefix) {
			ids = append(ids, o.OrgID)
		}
	}
	return ids, nil
}
func (s *e2eOrgStore) UpdateOrgSubtree(context.Context, organization.Organization, string, int) error {
	return nil
}
func (s *e2eOrgStore) CountChildren(context.Context, string) (int, error) { return 0, nil }
func (s *e2eOrgStore) CountMembers(context.Context, string) (int, error)  { return 0, nil }
func (s *e2eOrgStore) SoftDeleteOrg(context.Context, string, time.Time) error {
	return nil
}
func (s *e2eOrgStore) AddMembership(_ context.Context, m organization.Membership) error {
	s.mu.Lock()
	s.memberships = append(s.memberships, m)
	s.mu.Unlock()
	return nil
}
func (s *e2eOrgStore) RemoveMembership(context.Context, string, string, time.Time) error { return nil }
func (s *e2eOrgStore) ListUserMemberships(_ context.Context, uid string) ([]organization.Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []organization.Membership
	for _, m := range s.memberships {
		if m.UserID == uid {
			out = append(out, m)
		}
	}
	return out, nil
}
func (s *e2eOrgStore) ListOrgMembers(_ context.Context, oid string) ([]organization.Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []organization.Membership
	for _, m := range s.memberships {
		if m.OrgID == oid {
			out = append(out, m)
		}
	}
	return out, nil
}

type e2eMenuStore struct {
	mu    sync.Mutex
	menus []navigation.Menu
}

func (s *e2eMenuStore) Ping(context.Context) error { return nil }
func (s *e2eMenuStore) CreateMenu(_ context.Context, m navigation.Menu) error {
	s.mu.Lock()
	s.menus = append(s.menus, m)
	s.mu.Unlock()
	return nil
}
func (s *e2eMenuStore) GetMenuByID(_ context.Context, id string) (navigation.Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.menus {
		if m.ID == id {
			return m, nil
		}
	}
	return navigation.Menu{}, navigation.ErrMenuNotFound
}
func (s *e2eMenuStore) ListMenus(context.Context) ([]navigation.Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]navigation.Menu(nil), s.menus...), nil
}
func (s *e2eMenuStore) UpdateMenuSubtree(context.Context, navigation.Menu, string, int) error {
	return nil
}
func (s *e2eMenuStore) CountChildren(context.Context, string) (int, error)        { return 0, nil }
func (s *e2eMenuStore) SoftDeleteMenu(context.Context, string, time.Time) error   { return nil }

type e2eAuditStore struct {
	mu     sync.Mutex
	events []audit.Event
}

func (s *e2eAuditStore) Ping(context.Context) error { return nil }
func (s *e2eAuditStore) Insert(_ context.Context, e audit.Event) error {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	return nil
}
func (s *e2eAuditStore) List(context.Context, audit.Query) ([]audit.Event, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]audit.Event(nil), s.events...), int64(len(s.events)), nil
}

type e2eDictStore struct {
	mu    sync.Mutex
	types map[string]dict.DictType
	items map[string]dict.DictItem
}

func (s *e2eDictStore) Ping(context.Context) error { return nil }
func (s *e2eDictStore) CreateType(_ context.Context, t dict.DictType) error {
	s.mu.Lock()
	s.types[t.Code] = t
	s.mu.Unlock()
	return nil
}
func (s *e2eDictStore) GetTypeByCode(_ context.Context, code string) (dict.DictType, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.types[code]
	if !ok {
		return dict.DictType{}, dict.ErrDictTypeNotFound
	}
	return t, nil
}
func (s *e2eDictStore) ListTypes(context.Context) ([]dict.DictType, error)          { return nil, nil }
func (s *e2eDictStore) SoftDeleteType(context.Context, string, time.Time) error     { return nil }
func (s *e2eDictStore) CreateItem(_ context.Context, item dict.DictItem) error {
	s.mu.Lock()
	s.items[item.ID] = item
	s.mu.Unlock()
	return nil
}
func (s *e2eDictStore) GetItemByID(_ context.Context, id string) (dict.DictItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[id]
	if !ok {
		return dict.DictItem{}, dict.ErrDictItemNotFound
	}
	return it, nil
}
func (s *e2eDictStore) UpdateItem(context.Context, dict.DictItem) error         { return nil }
func (s *e2eDictStore) SoftDeleteItem(context.Context, string, time.Time) error { return nil }
func (s *e2eDictStore) ListActiveItemsByType(_ context.Context, code string) ([]dict.DictItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []dict.DictItem
	for _, it := range s.items {
		if it.TypeCode == code && it.Status == "active" {
			out = append(out, it)
		}
	}
	return out, nil
}
func (s *e2eDictStore) ListAllItemsByType(_ context.Context, code string) ([]dict.DictItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []dict.DictItem
	for _, it := range s.items {
		if it.TypeCode == code {
			out = append(out, it)
		}
	}
	return out, nil
}

// --- 完整端到端集成测试 ---

func TestMinimalAppFullStackEndToEnd(t *testing.T) {
	bundle, err := BuildApp(AppDeps{
		AppName:        "tenon-e2e",
		HTTPServerOpts: []httpserver.Option{httpserver.WithListener(newMemListener())},
		UserStore:      &e2eUserStore{users: make(map[string]identity.User)},
		SessionStore:   &e2eSessionStore{sessions: make(map[string]identity.CreateSessionInput)},
		AuthzStore: &e2eAuthzStore{
			roles:     make(map[string]authorization.Role),
			userRoles: make(map[string][]string),
			rolePerms: make(map[string][]string),
		},
		AuthzCache: &e2eAuthzCache{ver: 1, entries: make(map[string]authorization.AuthzContext)},
		OrgStore:   &e2eOrgStore{orgs: make(map[string]organization.Organization)},
		MenuStore:  &e2eMenuStore{},
		AuditStore: &e2eAuditStore{},
		DictStore: &e2eDictStore{
			types: make(map[string]dict.DictType),
			items: make(map[string]dict.DictItem),
		},
	})
	if err != nil {
		t.Fatalf("BuildApp failed: %v", err)
	}

	ctx := context.Background()
	if err := bundle.App.Start(ctx); err != nil {
		t.Fatalf("App.Start failed: %v", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if stopErr := bundle.App.Stop(stopCtx); stopErr != nil {
			t.Errorf("App.Stop failed: %v", stopErr)
		}
		_ = bundle.Bus.Close(stopCtx)
	}()

	h := bundle.Server.Handler()

	// 1. 验证聚合健康检查 /healthz
	recHealth := httptest.NewRecorder()
	h.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected 200 /healthz, got %d body=%s", recHealth.Code, recHealth.Body.String())
	}
	var health tenon.HealthReport
	if err := json.Unmarshal(recHealth.Body.Bytes(), &health); err != nil || health.Status != tenon.HealthStatusUp {
		t.Fatalf("unexpected health report: %+v err=%v", health, err)
	}

	// 2. 初始化基础数据（用户、组织、菜单、审计、字典）
	u, err := bundle.Identity.Service().CreateUser(ctx, "admin", "Admin@2026!", "管理员", "", "admin@tenon.io")
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	org, _ := bundle.Organization.Service().Create(ctx, organization.CreateInput{Code: "hq", Name: "总部", OrgType: "company"})
	_, _ = bundle.Organization.Service().AddMembership(ctx, u.UserID, org.OrgID, true)
	_, _ = bundle.Navigation.Service().Create(ctx, navigation.CreateMenuInput{Name: "首页", MenuType: "menu", RoutePath: "/home"})
	_, _ = bundle.Audit.Service().Record(ctx, audit.Event{ActorID: u.UserID, ActorKind: "user", Outcome: audit.OutcomeSuccess, Action: "app.init", TargetKind: "system", TargetID: "sys"})
	_, _ = bundle.Dict.Service().CreateType(ctx, dict.CreateTypeInput{Code: "status", Name: "状态"})
	_, _ = bundle.Dict.Service().CreateItem(ctx, dict.CreateItemInput{TypeCode: "status", Label: "启用", Value: "active"})

	// 3. 登录获取 ka1./kr1. Opaque Token
	loginPayload, _ := json.Marshal(map[string]string{"account": "admin", "password": "Admin@2026!"})
	recLogin := httptest.NewRecorder()
	h.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginPayload)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	var pair identity.TokenPair
	_ = json.Unmarshal(recLogin.Body.Bytes(), &pair)

	doAuthGet := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 4. 未认证访问受保护路由 -> 401
	rec401 := httptest.NewRecorder()
	h.ServeHTTP(rec401, httptest.NewRequest(http.MethodGet, "/api/v1/admin/authz/roles", nil))
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec401.Code)
	}

	// 5. 已认证但未赋权访问管理路由 -> 403
	if rec := doAuthGet("/api/v1/admin/authz/roles"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without role, got %d", rec.Code)
	}

	// 6. 赋予 super_admin 角色后，打通全部 6 个业务域端到端路由
	if err := bundle.Authz.Service().AssignUserRoles(ctx, u.UserID, []string{"rol_super"}); err != nil {
		t.Fatalf("AssignUserRoles failed: %v", err)
	}

	for _, path := range []string{
		"/api/v1/auth/me",
		"/api/v1/auth/permissions",
		"/api/v1/admin/authz/roles",
		"/api/v1/admin/organizations/tree",
		"/api/v1/navigation/menus/me",
		"/api/v1/audit/events",
		"/api/v1/dict/status/items",
	} {
		rec := doAuthGet(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}
