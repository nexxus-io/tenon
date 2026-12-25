package authorization

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

// UserIDExtractor 定义从请求 Context 提取当前用户 ID 的函数（与 identity.UserIDFromContext 签名一致）。
type UserIDExtractor func(ctx context.Context) (string, bool)

// RequirePermission 返回基于 Tenon httpserver 的 RBAC 权限校验中间件。
// Valkey 不可用或策略更新中返回 503，绝不降级放行。
func (m *Module) RequirePermission(userIDFromCtx UserIDExtractor, permission string) httpserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if userIDFromCtx == nil {
				httpserver.WriteError(w, ErrAuthzStoreUnavailable)
				return
			}
			userID, ok := userIDFromCtx(r.Context())
			if !ok || userID == "" {
				httpserver.WriteError(w, errx.Unauthorized("UNAUTHORIZED", "未认证请求"))
				return
			}
			allowed, err := m.svc.HasPermission(r.Context(), userID, permission)
			if err != nil {
				httpserver.WriteError(w, err)
				return
			}
			if !allowed {
				httpserver.WriteError(w, ErrPermissionDenied)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RegisterAdminRoutes 将角色与权限管理路由显式挂载到 httpserver.Router。
func (m *Module) RegisterAdminRoutes(router httpserver.Router, authMW httpserver.Middleware, userIDFromCtx UserIDExtractor) {
	admin := router.Group("/api/v1/admin/authz", authMW)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:role:read")).
		HandleFunc("GET /roles", m.handleListRoles)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:role:read")).
		HandleFunc("GET /roles/{role_id}/permissions", m.handleGetRolePermissions)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:role:create")).
		HandleFunc("POST /roles", m.handleCreateRole)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:role:update")).
		HandleFunc("PUT /roles/{role_id}", m.handleUpdateRole)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:role:delete")).
		HandleFunc("DELETE /roles/{role_id}", m.handleDeleteRole)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:role:update")).
		HandleFunc("PUT /roles/{role_id}/permissions", m.handleSetRolePermissions)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:user-role:assign")).
		HandleFunc("PUT /users/{user_id}/roles", m.handleAssignUserRoles)

	admin.Group("", m.RequirePermission(userIDFromCtx, "tenon:permission:read")).
		HandleFunc("GET /permissions", m.handleListPermissions)
}

func (m *Module) handleListRoles(w http.ResponseWriter, r *http.Request) {
	roles, err := m.svc.ListRoles(r.Context())
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": roles})
}

func (m *Module) handleCreateRole(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code        string `json:"code"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("AUTHZ_BAD_REQUEST", "请求体格式错误"))
		return
	}
	role, err := m.svc.CreateRole(r.Context(), req.Code, req.Name, req.Description)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusCreated, role)
}

func (m *Module) handleGetRolePermissions(w http.ResponseWriter, r *http.Request) {
	perms, err := m.svc.ListRolePermissions(r.Context(), r.PathValue("role_id"))
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"permissions": perms})
}

func (m *Module) handleUpdateRole(w http.ResponseWriter, r *http.Request) {
	var in UpdateRoleInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, errx.BadRequest("AUTHZ_BAD_REQUEST", "请求体格式错误"))
		return
	}
	role, err := m.svc.UpdateRole(r.Context(), r.PathValue("role_id"), in)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, role)
}

func (m *Module) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
	if err := m.svc.DeleteRole(r.Context(), r.PathValue("role_id")); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (m *Module) handleSetRolePermissions(w http.ResponseWriter, r *http.Request) {
	roleID := r.PathValue("role_id")
	var req struct {
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("AUTHZ_BAD_REQUEST", "请求体格式错误"))
		return
	}
	if err := m.svc.SetRolePermissions(r.Context(), roleID, req.Permissions); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (m *Module) handleAssignUserRoles(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("user_id")
	var req struct {
		RoleIDs []string `json:"role_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("AUTHZ_BAD_REQUEST", "请求体格式错误"))
		return
	}
	if err := m.svc.AssignUserRoles(r.Context(), userID, req.RoleIDs); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "assigned"})
}

func (m *Module) handleListPermissions(w http.ResponseWriter, _ *http.Request) {
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": m.svc.Permissions()})
}
