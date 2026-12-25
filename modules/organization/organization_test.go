package organization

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

type memOrgStore struct {
	mu          sync.Mutex
	orgs        map[string]Organization
	memberships []Membership
}

func newMemOrgStore() *memOrgStore {
	return &memOrgStore{orgs: make(map[string]Organization)}
}

func (s *memOrgStore) Ping(context.Context) error { return nil }

func (s *memOrgStore) CreateOrg(_ context.Context, org Organization) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.orgs {
		if o.Code == org.Code {
			return ErrDuplicateCode
		}
	}
	s.orgs[org.ID] = org
	return nil
}

func (s *memOrgStore) GetOrgByID(_ context.Context, id string) (Organization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orgs[id]
	if !ok {
		return Organization{}, ErrOrganizationNotFound
	}
	return o, nil
}

func (s *memOrgStore) GetOrgByOrgID(_ context.Context, orgID string) (Organization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.orgs {
		if o.OrgID == orgID {
			return o, nil
		}
	}
	return Organization{}, ErrOrganizationNotFound
}

func (s *memOrgStore) ListOrgs(context.Context) ([]Organization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Organization, 0, len(s.orgs))
	for _, o := range s.orgs {
		out = append(out, o)
	}
	return out, nil
}

func (s *memOrgStore) ListSubtreeOrgIDs(_ context.Context, pathPrefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, o := range s.orgs {
		if strings.HasPrefix(o.Path, pathPrefix) {
			ids = append(ids, o.OrgID)
		}
	}
	return ids, nil
}

func (s *memOrgStore) UpdateOrgSubtree(_ context.Context, org Organization, oldPath string, levelDelta int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orgs[org.ID] = org
	if oldPath != org.Path {
		for id, o := range s.orgs {
			if id != org.ID && strings.HasPrefix(o.Path, oldPath) {
				o.Path = org.Path + strings.TrimPrefix(o.Path, oldPath)
				o.Level += levelDelta
				s.orgs[id] = o
			}
		}
	}
	return nil
}

func (s *memOrgStore) CountChildren(_ context.Context, id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, o := range s.orgs {
		if o.ParentID == id {
			n++
		}
	}
	return n, nil
}

func (s *memOrgStore) CountMembers(_ context.Context, orgID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.memberships {
		if m.OrgID == orgID {
			n++
		}
	}
	return n, nil
}

func (s *memOrgStore) SoftDeleteOrg(_ context.Context, id string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.orgs[id]; !ok {
		return ErrOrganizationNotFound
	}
	delete(s.orgs, id)
	return nil
}

func (s *memOrgStore) AddMembership(_ context.Context, m Membership) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cur := range s.memberships {
		if cur.UserID == m.UserID && cur.OrgID == m.OrgID {
			return ErrDuplicateMembership
		}
	}
	if m.IsPrimary {
		for i := range s.memberships {
			if s.memberships[i].UserID == m.UserID {
				s.memberships[i].IsPrimary = false
			}
		}
	}
	s.memberships = append(s.memberships, m)
	return nil
}

func (s *memOrgStore) RemoveMembership(_ context.Context, userID, orgID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, m := range s.memberships {
		if m.UserID == userID && m.OrgID == orgID {
			s.memberships = append(s.memberships[:i], s.memberships[i+1:]...)
			return nil
		}
	}
	return ErrMembershipNotFound
}

func (s *memOrgStore) ListUserMemberships(_ context.Context, userID string) ([]Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Membership
	for _, m := range s.memberships {
		if m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *memOrgStore) ListOrgMembers(_ context.Context, orgID string) ([]Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Membership
	for _, m := range s.memberships {
		if m.OrgID == orgID {
			out = append(out, m)
		}
	}
	return out, nil
}

type stubInvalidator struct {
	mu    sync.Mutex
	users []string
}

func (s *stubInvalidator) InvalidateUsers(_ context.Context, userIDs ...string) error {
	s.mu.Lock()
	s.users = append(s.users, userIDs...)
	s.mu.Unlock()
	return nil
}

func TestOrganizationTreeCycleGuardsAndMemberships(t *testing.T) {
	store := newMemOrgStore()
	inv := &stubInvalidator{}
	mod, err := NewWithStore(store, Options{AuthzInvalidator: inv})
	if err != nil {
		t.Fatalf("NewWithStore failed: %v", err)
	}
	var _ tenon.Module = mod
	var _ tenon.HealthChecker = mod

	ctx := context.Background()
	root, err := mod.Service().Create(ctx, CreateInput{Code: "hq", Name: "总部", OrgType: "company"})
	if err != nil {
		t.Fatalf("Create root failed: %v", err)
	}
	dept, err := mod.Service().Create(ctx, CreateInput{ParentID: root.ID, Code: "eng", Name: "研发中心", OrgType: "department"})
	if err != nil {
		t.Fatalf("Create dept failed: %v", err)
	}
	team, err := mod.Service().Create(ctx, CreateInput{ParentID: dept.ID, Code: "be", Name: "后端组", OrgType: "team"})
	if err != nil {
		t.Fatalf("Create team failed: %v", err)
	}

	// 1. 禁止将父节点移动到子孙节点下（防成环）
	if _, err := mod.Service().Update(ctx, root.ID, UpdateInput{ParentID: &team.ID}); !errors.Is(err, ErrCycleDetected) {
		t.Fatalf("expected ErrCycleDetected, got %v", err)
	}

	// 2. 子树查询应包含全部 3 个节点
	subIDs, err := mod.Service().ListSubtreeOrgIDs(ctx, root.OrgID)
	if err != nil || len(subIDs) != 3 {
		t.Fatalf("expected 3 subtree orgs, got %v err=%v", subIDs, err)
	}

	// 3. 存在子节点禁止删除
	if err := mod.Service().Delete(ctx, root.ID); !errors.Is(err, ErrHasChildren) {
		t.Fatalf("expected ErrHasChildren, got %v", err)
	}

	// 4. 绑定多组织与主组织唯一性 + 触发授权缓存失效
	_, err = mod.Service().AddMembership(ctx, "usr_1", dept.OrgID, true)
	if err != nil {
		t.Fatalf("AddMembership dept failed: %v", err)
	}
	_, err = mod.Service().AddMembership(ctx, "usr_1", team.OrgID, true)
	if err != nil {
		t.Fatalf("AddMembership team failed: %v", err)
	}
	orgIDs, primary, err := mod.Service().ListUserOrgIDs(ctx, "usr_1")
	if err != nil || len(orgIDs) != 2 || primary != team.OrgID {
		t.Fatalf("unexpected user orgs: ids=%v primary=%q err=%v", orgIDs, primary, err)
	}
	if len(inv.users) != 2 {
		t.Fatalf("expected 2 invalidation callbacks, got %d", len(inv.users))
	}

	// 5. 存在成员禁止删除
	if err := mod.Service().Delete(ctx, team.ID); !errors.Is(err, ErrHasMembers) {
		t.Fatalf("expected ErrHasMembers, got %v", err)
	}
}

func TestOrganizationHTTPTreeRoute(t *testing.T) {
	store := newMemOrgStore()
	mod, _ := NewWithStore(store, Options{})
	root, _ := mod.Service().Create(context.Background(), CreateInput{Code: "hq", Name: "总部", OrgType: "company"})

	srv := httpserver.New()
	noopAuth := func(next http.Handler) http.Handler { return next }
	mod.RegisterAdminRoutes(srv.Router(), noopAuth, nil)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/organizations/tree", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 tree, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items []*TreeNode `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Items) != 1 {
		t.Fatalf("unexpected tree response: %+v err=%v", resp, err)
	}

	// 验证 POST /{id}/members 与 DELETE /{id}/members/{user_id} 使用统一 {id} 路径参数
	addBody := strings.NewReader(`{"user_id":"usr_http_1","is_primary":true}`)
	addRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(addRec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/organizations/"+root.OrgID+"/members", addBody))
	if addRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 add member, got %d body=%s", addRec.Code, addRec.Body.String())
	}

	// 验证 GET /{id}/members 查询成员列表
	listRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/organizations/"+root.OrgID+"/members", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 list members, got %d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []OrgMember `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Items) != 1 || listResp.Items[0].UserID != "usr_http_1" || !listResp.Items[0].IsPrimary {
		t.Fatalf("unexpected list members response: %+v err=%v", listResp, err)
	}

	delRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/v1/admin/organizations/"+root.OrgID+"/members/usr_http_1", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 remove member, got %d body=%s", delRec.Code, delRec.Body.String())
	}
}
