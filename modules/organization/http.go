package organization

import (
	"encoding/json"
	"net/http"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

// PermissionGuard 定义生成权限校验中间件的函数，解耦 organization 与 authorization 模块。
type PermissionGuard func(permission string) httpserver.Middleware

// RegisterAdminRoutes 将组织树与成员归属管理路由显式挂载到 httpserver.Router。
func (m *Module) RegisterAdminRoutes(router httpserver.Router, authMW httpserver.Middleware, requirePerm PermissionGuard) {
	admin := router.Group("/api/v1/admin/organizations", authMW)

	wrap := func(perm string) httpserver.Router {
		if requirePerm != nil {
			return admin.Group("", requirePerm(perm))
		}
		return admin
	}

	wrap("tenon:org:read").HandleFunc("GET /tree", m.handleTree)
	wrap("tenon:org:create").HandleFunc("POST /", m.handleCreate)
	wrap("tenon:org:update").HandleFunc("PUT /{id}", m.handleUpdate)
	wrap("tenon:org:delete").HandleFunc("DELETE /{id}", m.handleDelete)
	wrap("tenon:org:read").HandleFunc("GET /{id}/members", m.handleListMembers)
	wrap("tenon:org:member-manage").HandleFunc("POST /{id}/members", m.handleAddMember)
	wrap("tenon:org:member-manage").HandleFunc("DELETE /{id}/members/{user_id}", m.handleRemoveMember)
}

func (m *Module) handleTree(w http.ResponseWriter, r *http.Request) {
	tree, err := m.svc.ListTree(r.Context())
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": tree})
}

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, errx.BadRequest("ORG_BAD_REQUEST", "请求体格式错误"))
		return
	}
	org, err := m.svc.Create(r.Context(), in)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusCreated, org)
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, errx.BadRequest("ORG_BAD_REQUEST", "请求体格式错误"))
		return
	}
	org, err := m.svc.Update(r.Context(), id, in)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, org)
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) {
	if err := m.svc.Delete(r.Context(), r.PathValue("id")); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (m *Module) handleListMembers(w http.ResponseWriter, r *http.Request) {
	members, err := m.svc.ListMembers(r.Context(), r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": members})
}

func (m *Module) handleAddMember(w http.ResponseWriter, r *http.Request) {
	orgID := r.PathValue("id")
	var req struct {
		UserID    string `json:"user_id"`
		IsPrimary bool   `json:"is_primary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("ORG_BAD_REQUEST", "请求体格式错误"))
		return
	}
	membership, err := m.svc.AddMembership(r.Context(), req.UserID, orgID, req.IsPrimary)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusCreated, membership)
}

func (m *Module) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	if err := m.svc.RemoveMembership(r.Context(), r.PathValue("user_id"), r.PathValue("id")); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}
