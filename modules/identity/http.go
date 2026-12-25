package identity

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

// PermissionGuard 定义生成权限校验中间件的函数，解耦 identity 与 authorization 模块。
type PermissionGuard func(permission string) httpserver.Middleware

type principalCtxKey struct{}

// WithPrincipal 将已认证身份注入 context.Context。
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFromContext 从 context.Context 中提取已认证身份。
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(principalCtxKey{}).(Principal)
	return p, ok && p.UserID != ""
}

// UserIDFromContext 从 context.Context 中提取当前登录用户的 user_id。
func UserIDFromContext(ctx context.Context) (string, bool) {
	p, ok := PrincipalFromContext(ctx)
	if !ok {
		return "", false
	}
	return p.UserID, true
}

// RequireAuth 返回基于纯 Valkey DB0 鉴权的标准化 HTTP 中间件。
func (m *Module) RequireAuth() httpserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			rawToken := extractBearerToken(r)
			if rawToken == "" {
				httpserver.WriteError(w, ErrInvalidToken)
				return
			}
			principal, err := m.svc.Authenticate(r.Context(), rawToken)
			if err != nil {
				httpserver.WriteError(w, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	}
}

// RegisterRoutes 将认证路由显式挂载到 Tenon httpserver.Router。
func (m *Module) RegisterRoutes(router httpserver.Router) {
	auth := router.Group("/api/v1/auth")
	auth.HandleFunc("POST /login", m.handleLogin)
	auth.HandleFunc("POST /refresh", m.handleRefresh)

	protected := router.Group("/api/v1/auth", m.RequireAuth())
	protected.HandleFunc("POST /logout", m.handleLogout)
	protected.HandleFunc("GET /me", m.handleMe)
	protected.HandleFunc("GET /permissions", m.handlePermissions)
	protected.HandleFunc("POST /password", m.handleChangePassword)
}

// RegisterAdminRoutes 将用户管理路由显式挂载到 Tenon httpserver.Router（路径参数统一使用 {id}）。
func (m *Module) RegisterAdminRoutes(router httpserver.Router, authMW httpserver.Middleware, requirePerm PermissionGuard) {
	admin := router.Group("/api/v1/admin", authMW)
	wrap := func(perm string) httpserver.Router {
		if requirePerm != nil {
			return admin.Group("", requirePerm(perm))
		}
		return admin
	}

	wrap(PermUserRead).HandleFunc("GET /users", m.handleAdminListUsers)
	wrap(PermUserCreate).HandleFunc("POST /users", m.handleAdminCreateUser)
	wrap(PermUserUpdate).HandleFunc("PUT /users/{id}", m.handleAdminUpdateUser)
	wrap(PermUserResetPassword).HandleFunc("POST /users/{id}/reset-password", m.handleAdminResetPassword)
}

func (m *Module) handleLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Account  string `json:"account"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
		return
	}
	account := strings.TrimSpace(req.Account)
	if account == "" {
		account = strings.TrimSpace(req.Username)
	}
	pair, err := m.svc.Login(r.Context(), account, req.Password, clientIPFromRequest(r), r.UserAgent())
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	m.writeRefreshCookie(w, pair.RefreshToken, pair.RefreshExp)
	httpserver.WriteJSON(w, http.StatusOK, pair)
}

func (m *Module) handleRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var rawRefresh string
	if m.enableRefreshCookie {
		if c, err := r.Cookie(m.refreshCookieName); err == nil {
			rawRefresh = strings.TrimSpace(c.Value)
		}
	}
	if rawRefresh == "" && r.Body != nil {
		var req struct {
			RefreshToken string `json:"refresh_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
			return
		}
		rawRefresh = strings.TrimSpace(req.RefreshToken)
	}
	pair, err := m.svc.Refresh(r.Context(), rawRefresh)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	m.writeRefreshCookie(w, pair.RefreshToken, pair.RefreshExp)
	httpserver.WriteJSON(w, http.StatusOK, pair)
}

func (m *Module) handleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		httpserver.WriteError(w, ErrInvalidToken)
		return
	}
	if err := m.svc.Logout(r.Context(), p); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	m.clearRefreshCookie(w)
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (m *Module) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("page_size"))
	items, total, err := m.svc.ListUsers(r.Context(), ListUsersQuery{
		Keyword:  q.Get("keyword"),
		Status:   q.Get("status"),
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	if items == nil {
		items = []User{}
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"total": total,
		"items": items,
	})
}

func (m *Module) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
		Phone       string `json:"phone"`
		Email       string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
		return
	}
	u, err := m.svc.CreateUser(r.Context(), req.Username, req.Password, req.DisplayName, req.Phone, req.Email)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusCreated, u)
}

func (m *Module) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("id")
	var in UpdateUserInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
		return
	}
	u, err := m.svc.UpdateUser(r.Context(), userID, in)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, u)
}

func (m *Module) handleAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("id")
	var req struct {
		NewPassword        string `json:"new_password"`
		MustChangePassword *bool  `json:"must_change_password,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
		return
	}
	mustChange := true
	if req.MustChangePassword != nil {
		mustChange = *req.MustChangePassword
	}
	if err := m.svc.AdminResetPassword(r.Context(), userID, req.NewPassword, mustChange); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "password_reset"})
}

func (m *Module) writeRefreshCookie(w http.ResponseWriter, token string, exp time.Time) {
	if !m.enableRefreshCookie || token == "" {
		return
	}
	maxAge := int(time.Until(exp).Seconds())
	if maxAge < 0 {
		maxAge = 0
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.refreshCookieName,
		Value:    token,
		Path:     m.refreshCookiePath,
		Expires:  exp,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   m.refreshCookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (m *Module) clearRefreshCookie(w http.ResponseWriter) {
	if !m.enableRefreshCookie {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.refreshCookieName,
		Value:    "",
		Path:     m.refreshCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   m.refreshCookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (m *Module) handleMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		httpserver.WriteError(w, ErrInvalidToken)
		return
	}
	user, err := m.svc.GetUser(r.Context(), p.UserID)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, user)
}

func (m *Module) handlePermissions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		httpserver.WriteError(w, ErrInvalidToken)
		return
	}
	if m.authzViewer == nil {
		httpserver.WriteJSON(w, http.StatusOK, AuthzSnapshot{Roles: []string{}, Permissions: []string{}, OrgIDs: []string{}})
		return
	}
	snap, err := m.authzViewer.ViewAuthz(r.Context(), p.UserID)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, snap)
}

func (m *Module) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		httpserver.WriteError(w, ErrInvalidToken)
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
		return
	}
	if err := m.svc.ChangePassword(r.Context(), p.UserID, req.OldPassword, req.NewPassword); err != nil {
		httpserver.WriteError(w, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "password_changed"})
}

func extractBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func clientIPFromRequest(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx > 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return r.RemoteAddr
}
