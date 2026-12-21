package navigation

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

type memMenuStore struct {
	mu    sync.Mutex
	menus map[string]Menu
	order []string
}

func newMemMenuStore() *memMenuStore {
	return &memMenuStore{menus: make(map[string]Menu)}
}

func (s *memMenuStore) Ping(context.Context) error { return nil }
func (s *memMenuStore) CreateMenu(_ context.Context, m Menu) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.menus[m.ID] = m
	s.order = append(s.order, m.ID)
	return nil
}
func (s *memMenuStore) GetMenuByID(_ context.Context, id string) (Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.menus[id]
	if !ok {
		return Menu{}, ErrMenuNotFound
	}
	return m, nil
}
func (s *memMenuStore) ListMenus(context.Context) ([]Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Menu, 0, len(s.order))
	for _, id := range s.order {
		if m, ok := s.menus[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}
func (s *memMenuStore) CountChildren(_ context.Context, id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.menus {
		if m.ParentID == id {
			n++
		}
	}
	return n, nil
}
func (s *memMenuStore) SoftDeleteMenu(_ context.Context, id string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.menus[id]; !ok {
		return ErrMenuNotFound
	}
	delete(s.menus, id)
	return nil
}

type stubResolver struct {
	perms        map[string][]string
	superAdmins  map[string]bool
}

func (r stubResolver) ResolveUserPermissions(_ context.Context, userID string) ([]string, bool, error) {
	return r.perms[userID], r.superAdmins[userID], nil
}

func TestNavigationMenusMePermissionFilterAndEmptyDirPrune(t *testing.T) {
	store := newMemMenuStore()
	resolver := stubResolver{
		perms:       map[string][]string{"usr_op": {"tenon:user:read"}},
		superAdmins: map[string]bool{"usr_admin": true},
	}
	mod, err := NewWithStore(store, Options{PermissionResolver: resolver})
	if err != nil {
		t.Fatalf("NewWithStore failed: %v", err)
	}
	var _ tenon.Module = mod
	var _ tenon.HealthChecker = mod

	ctx := context.Background()
	sysDir, _ := mod.Service().Create(ctx, CreateMenuInput{Name: "系统管理", MenuType: "directory"})
	_, _ = mod.Service().Create(ctx, CreateMenuInput{ParentID: sysDir.ID, Name: "用户管理", MenuType: "menu", RoutePath: "/users", PermissionCode: "tenon:user:read"})
	_, _ = mod.Service().Create(ctx, CreateMenuInput{ParentID: sysDir.ID, Name: "角色管理", MenuType: "menu", RoutePath: "/roles", PermissionCode: "tenon:role:read"})

	// 空目录（其下子菜单无权限时应被自动裁剪）
	secDir, _ := mod.Service().Create(ctx, CreateMenuInput{Name: "安全审计", MenuType: "directory"})
	_, _ = mod.Service().Create(ctx, CreateMenuInput{ParentID: secDir.ID, Name: "审计日志", MenuType: "menu", RoutePath: "/audit", PermissionCode: "tenon:audit:read"})

	// 1. 普通用户仅看到 系统管理 -> 用户管理，安全审计空目录被裁剪
	opMenus, err := mod.Service().ListMyMenus(ctx, "usr_op")
	if err != nil {
		t.Fatalf("ListMyMenus op failed: %v", err)
	}
	if len(opMenus) != 1 || opMenus[0].Name != "系统管理" || len(opMenus[0].Children) != 1 || opMenus[0].Children[0].Name != "用户管理" {
		t.Fatalf("unexpected op menus: %+v", opMenus)
	}

	// 2. super_admin 看到全部 2 个目录
	adminMenus, err := mod.Service().ListMyMenus(ctx, "usr_admin")
	if err != nil || len(adminMenus) != 2 {
		t.Fatalf("expected 2 root dirs for super_admin, got %d err=%v", len(adminMenus), err)
	}

	// 3. HTTP GET /api/v1/navigation/menus/me 验证
	srv := httpserver.New()
	noopAuth := func(next http.Handler) http.Handler { return next }
	mod.RegisterRoutes(srv.Router(), noopAuth, func(context.Context) (string, bool) { return "usr_op", true })

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/navigation/menus/me", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items []*MenuNode `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Items) != 1 {
		t.Fatalf("unexpected HTTP menu response: %+v err=%v", resp, err)
	}
}
