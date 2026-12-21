package identity

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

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
	httpserver.WriteJSON(w, http.StatusOK, pair)
}

func (m *Module) handleRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, errx.BadRequest("IDENTITY_BAD_REQUEST", "请求体格式错误"))
		return
	}
	pair, err := m.svc.Refresh(r.Context(), req.RefreshToken)
	if err != nil {
		httpserver.WriteError(w, err)
		return
	}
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
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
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
