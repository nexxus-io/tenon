package identity

import (
	"bytes"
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

type memUserStore struct {
	mu       sync.Mutex
	byUserID map[string]User
	logs     []LoginLog
	findHits int
}

func newMemUserStore() *memUserStore {
	return &memUserStore{byUserID: make(map[string]User)}
}

func (s *memUserStore) FindByLogin(_ context.Context, account string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.findHits++
	for _, u := range s.byUserID {
		if u.Username == account || u.Email == account || u.Phone == account {
			return u, nil
		}
	}
	return User{}, ErrUserNotFound
}

func (s *memUserStore) FindByUserID(_ context.Context, userID string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.findHits++
	u, ok := s.byUserID[userID]
	if !ok {
		return User{}, ErrUserNotFound
	}
	return u, nil
}

func (s *memUserStore) CreateUser(_ context.Context, u User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.byUserID {
		if existing.Username == u.Username {
			return ErrDuplicateUser
		}
	}
	s.byUserID[u.UserID] = u
	return nil
}

func (s *memUserStore) ListUsers(_ context.Context, q ListUsersQuery) ([]User, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kw := strings.ToLower(strings.TrimSpace(q.Keyword))
	var out []User
	for _, u := range s.byUserID {
		if q.Status != "" && u.Status != q.Status {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(u.Username), kw) && !strings.Contains(strings.ToLower(u.DisplayName), kw) {
			continue
		}
		out = append(out, u)
	}
	return out, int64(len(out)), nil
}

func (s *memUserStore) UpdateUser(_ context.Context, u User) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byUserID[u.UserID]; !ok {
		return ErrUserNotFound
	}
	s.byUserID[u.UserID] = u
	return nil
}

func (s *memUserStore) UpdatePassword(_ context.Context, userID, passwordHash string, mustChange bool, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byUserID[userID]
	if !ok {
		return ErrUserNotFound
	}
	u.PasswordHash = passwordHash
	u.MustChangePassword = mustChange
	u.UpdatedAt = updatedAt
	s.byUserID[userID] = u
	return nil
}

func (s *memUserStore) UpdateLastLogin(_ context.Context, userID string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.byUserID[userID]; ok {
		u.LastLoginAt = &at
		s.byUserID[userID] = u
	}
	return nil
}

func (s *memUserStore) SetStatus(_ context.Context, userID, status string, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.byUserID[userID]
	if !ok {
		return ErrUserNotFound
	}
	u.Status = status
	u.UpdatedAt = updatedAt
	s.byUserID[userID] = u
	return nil
}

func (s *memUserStore) AppendLoginLog(_ context.Context, entry LoginLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, entry)
	return nil
}

type memSessionStore struct {
	mu          sync.Mutex
	unavailable bool
	sessions    map[string]CreateSessionInput
	usedRefresh map[string]bool
	failCount   map[string]int
}

func newMemSessionStore() *memSessionStore {
	return &memSessionStore{
		sessions:    make(map[string]CreateSessionInput),
		usedRefresh: make(map[string]bool),
		failCount:   make(map[string]int),
	}
}

func (m *memSessionStore) EnsureControl(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unavailable {
		return ErrAuthStoreUnavailable
	}
	return nil
}

func (m *memSessionStore) CreateSession(_ context.Context, in CreateSessionInput) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unavailable {
		return ErrAuthStoreUnavailable
	}
	m.sessions[in.SessionID] = in
	return nil
}

func (m *memSessionStore) Authenticate(_ context.Context, sid, accessHash string, now time.Time) (Principal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unavailable {
		return Principal{}, ErrAuthStoreUnavailable
	}
	sess, ok := m.sessions[sid]
	if !ok || !EqualHash(sess.AccessHash, accessHash) || now.After(sess.AccessExp) || now.After(sess.AbsoluteExp) {
		return Principal{}, ErrInvalidToken
	}
	return Principal{UserID: sess.UserID, Username: sess.Username, SessionID: sid}, nil
}

func (m *memSessionStore) RotateRefresh(_ context.Context, in RotateRefreshInput) (Principal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unavailable {
		return Principal{}, ErrAuthStoreUnavailable
	}
	usedKey := in.SessionID + ":" + in.OldRefreshHash
	if in.ReplayDetection && m.usedRefresh[usedKey] {
		delete(m.sessions, in.SessionID)
		return Principal{}, ErrTokenReplayed
	}
	sess, ok := m.sessions[in.SessionID]
	if !ok || !EqualHash(sess.RefreshHash, in.OldRefreshHash) || in.Now.After(sess.RefreshExp) {
		return Principal{}, ErrInvalidToken
	}
	if in.RefreshRotation {
		m.usedRefresh[usedKey] = true
	}
	sess.AccessHash = in.NewAccessHash
	sess.RefreshHash = in.NewRefreshHash
	sess.AccessExp = in.AccessExp
	sess.RefreshExp = in.RefreshExp
	m.sessions[in.SessionID] = sess
	return Principal{UserID: sess.UserID, Username: sess.Username, SessionID: in.SessionID}, nil
}

func (m *memSessionStore) RevokeSession(_ context.Context, _, sid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, sid)
	return nil
}

func (m *memSessionStore) RevokeAllSessions(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for sid, sess := range m.sessions {
		if sess.UserID == userID {
			delete(m.sessions, sid)
		}
	}
	return nil
}

func (m *memSessionStore) SetUserEnabled(_ context.Context, userID string, enabled bool) error {
	if !enabled {
		return m.RevokeAllSessions(context.Background(), userID)
	}
	return nil
}

func (m *memSessionStore) CheckLoginLocked(_ context.Context, loginAccount string, maxFailed int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unavailable {
		return false, ErrAuthStoreUnavailable
	}
	return m.failCount[loginAccount] >= maxFailed, nil
}

func (m *memSessionStore) RecordLoginFailure(_ context.Context, loginAccount string, _ time.Duration) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failCount[loginAccount]++
	return m.failCount[loginAccount], nil
}

func (m *memSessionStore) ClearLoginFailure(_ context.Context, loginAccount string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.failCount, loginAccount)
	return nil
}

func TestTokenAndArgon2id(t *testing.T) {
	sid, err := NewSessionID()
	if err != nil || !IsValidHexID(sid) {
		t.Fatalf("invalid session id: %q err=%v", sid, err)
	}
	rawAcc, hashAcc, err := NewAccessToken(sid)
	if err != nil {
		t.Fatalf("NewAccessToken failed: %v", err)
	}
	gotSid, gotHash, ok := ParseAccessToken(rawAcc)
	if !ok || gotSid != sid || !EqualHash(gotHash, hashAcc) {
		t.Fatalf("ParseAccessToken failed: ok=%v sid=%q", ok, gotSid)
	}
	if _, _, ok := ParseRefreshToken(rawAcc); ok {
		t.Fatal("access token must not parse as refresh token")
	}

	hashed, err := HashPassword("Tenon@2026!")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if match, err := VerifyPassword("Tenon@2026!", hashed); err != nil || !match {
		t.Fatalf("VerifyPassword failed: match=%v err=%v", match, err)
	}
	if match, err := VerifyPassword("WrongPass123", hashed); err != nil || match {
		t.Fatalf("expected mismatch, got match=%v err=%v", match, err)
	}
}

func TestIdentityAuthZeroPGReplayAndNoDowngrade(t *testing.T) {
	users := newMemUserStore()
	sessions := newMemSessionStore()
	mod, err := NewWithStores(users, sessions, Options{Policy: DefaultPolicy()})
	if err != nil {
		t.Fatalf("NewWithStores failed: %v", err)
	}
	var _ tenon.Module = mod
	var _ tenon.HealthChecker = mod

	ctx := context.Background()
	if err := mod.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	u, err := mod.Service().CreateUser(ctx, "alice", "StrongPass#2026", "Alice", "", "alice@example.com")
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}

	pair, err := mod.Service().Login(ctx, "alice", "StrongPass#2026", "10.0.0.1", "test-agent")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	// 验证正常鉴权绝不查询 PostgreSQL（findHits 在鉴权前后保持不变）
	hitsBefore := users.findHits
	principal, err := mod.Service().Authenticate(ctx, pair.AccessToken)
	if err != nil || principal.UserID != u.UserID {
		t.Fatalf("Authenticate failed: principal=%+v err=%v", principal, err)
	}
	if users.findHits != hitsBefore {
		t.Fatalf("Authenticate must NOT query PostgreSQL: before=%d after=%d", hitsBefore, users.findHits)
	}

	// 验证 Valkey 不可用时绝不降级放行（必须返回 503 ErrAuthStoreUnavailable）
	sessions.mu.Lock()
	sessions.unavailable = true
	sessions.mu.Unlock()
	if _, err := mod.Service().Authenticate(ctx, pair.AccessToken); !errors.Is(err, ErrAuthStoreUnavailable) {
		t.Fatalf("expected ErrAuthStoreUnavailable when valkey down, got %v", err)
	}
	sessions.mu.Lock()
	sessions.unavailable = false
	sessions.mu.Unlock()

	// 验证 Refresh 轮换与防重放：重放旧 Refresh Token 必须吊销整个会话
	rotated, err := mod.Service().Refresh(ctx, pair.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if _, err := mod.Service().Refresh(ctx, pair.RefreshToken); !errors.Is(err, ErrTokenReplayed) {
		t.Fatalf("expected ErrTokenReplayed on replayed refresh token, got %v", err)
	}
	// 会话家族已被吊销，新颁发的 AccessToken 也必须失效
	if _, err := mod.Service().Authenticate(ctx, rotated.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected revoked access token after replay, got %v", err)
	}
}

func TestIdentityHTTPMiddlewareAndRoutes(t *testing.T) {
	users := newMemUserStore()
	sessions := newMemSessionStore()
	mod, err := NewWithStores(users, sessions, Options{Policy: DefaultPolicy()})
	if err != nil {
		t.Fatalf("NewWithStores failed: %v", err)
	}
	_, _ = mod.Service().CreateUser(context.Background(), "bob", "StrongPass#2026", "Bob", "", "")

	srv := httpserver.New()
	mod.RegisterRoutes(srv.Router())

	// 1. 登录获取 Opaque Token
	loginBody, _ := json.Marshal(map[string]string{"account": "bob", "password": "StrongPass#2026"})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 login, got %d body=%s", rec.Code, rec.Body.String())
	}
	var pair TokenPair
	_ = json.Unmarshal(rec.Body.Bytes(), &pair)

	// 2. 携带 Bearer Token 访问 /api/v1/auth/me
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	meRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 /me, got %d body=%s", meRec.Code, meRec.Body.String())
	}
}

func TestIdentityAdminRoutesRevokeSessionsAndRefreshCookie(t *testing.T) {
	users := newMemUserStore()
	sessions := newMemSessionStore()
	mod, err := NewWithStores(users, sessions, Options{
		Policy:              DefaultPolicy(),
		EnableRefreshCookie: true,
		RefreshCookieSecure: true,
	})
	if err != nil {
		t.Fatalf("NewWithStores failed: %v", err)
	}

	srv := httpserver.New()
	mod.RegisterRoutes(srv.Router())
	noopAuth := func(next http.Handler) http.Handler { return next }
	mod.RegisterAdminRoutes(srv.Router(), noopAuth, nil)

	// 1. 管理员创建用户
	createRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(createRec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/users", strings.NewReader(`{"username":"charlie","password":"StrongPass#2026","display_name":"Charlie"}`)))
	if createRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 create user, got %d body=%s", createRec.Code, createRec.Body.String())
	}
	var created User
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	// 2. 登录：同时返回 JSON 与 HttpOnly SameSite=Strict Refresh Cookie
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"account":"charlie","password":"StrongPass#2026"}`)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 login, got %d", loginRec.Code)
	}
	var pair TokenPair
	_ = json.Unmarshal(loginRec.Body.Bytes(), &pair)

	var refreshCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == "tenon_refresh_token" {
			refreshCookie = c
		}
	}
	if refreshCookie == nil || !refreshCookie.HttpOnly || refreshCookie.SameSite != http.SameSiteStrictMode || !refreshCookie.Secure {
		t.Fatalf("expected HttpOnly Strict Secure refresh cookie, got %+v", refreshCookie)
	}

	// 3. 刷新：优先使用 Cookie（无需传 Body）
	refreshReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	refreshReq.AddCookie(refreshCookie)
	refreshRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("expected 200 cookie refresh, got %d body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var rotated TokenPair
	_ = json.Unmarshal(refreshRec.Body.Bytes(), &rotated)

	// 4. 刷新：Cookie 为空时回退 JSON Body
	bodyRefreshRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(bodyRefreshRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{"refresh_token":"`+rotated.RefreshToken+`"}`)))
	if bodyRefreshRec.Code != http.StatusOK {
		t.Fatalf("expected 200 body fallback refresh, got %d body=%s", bodyRefreshRec.Code, bodyRefreshRec.Body.String())
	}
	var rotated2 TokenPair
	_ = json.Unmarshal(bodyRefreshRec.Body.Bytes(), &rotated2)

	// 5. 管理员禁用用户：自动吊销该用户全部既有活跃会话
	disableRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(disableRec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/users/"+created.UserID, strings.NewReader(`{"status":"disabled"}`)))
	if disableRec.Code != http.StatusOK {
		t.Fatalf("expected 200 disable user, got %d body=%s", disableRec.Code, disableRec.Body.String())
	}
	if _, err := mod.Service().Authenticate(context.Background(), rotated2.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected session revoked after disabling user, got %v", err)
	}

	// 6. 重新启用并登录，再验证管理员重置密码默认 must_change_password=true 且吊销全部会话
	enableRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(enableRec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/users/"+created.UserID, strings.NewReader(`{"status":"active"}`)))
	if enableRec.Code != http.StatusOK {
		t.Fatalf("expected 200 re-enable user, got %d", enableRec.Code)
	}
	pair2, err := mod.Service().Login(context.Background(), "charlie", "StrongPass#2026", "127.0.0.1", "test")
	if err != nil {
		t.Fatalf("re-login failed: %v", err)
	}
	resetRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(resetRec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+created.UserID+"/reset-password", strings.NewReader(`{"new_password":"NewStrong#2026"}`)))
	if resetRec.Code != http.StatusOK {
		t.Fatalf("expected 200 reset password, got %d body=%s", resetRec.Code, resetRec.Body.String())
	}
	updatedUser, _ := mod.Service().GetUser(context.Background(), created.UserID)
	if !updatedUser.MustChangePassword {
		t.Fatal("expected must_change_password default true after admin reset")
	}
	if _, err := mod.Service().Authenticate(context.Background(), pair2.AccessToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected session revoked after admin reset password, got %v", err)
	}

	// 7. 分页列表查询
	listRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?keyword=charlie&status=active", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 list users, got %d body=%s", listRec.Code, listRec.Body.String())
	}

	// 8. 登出同步下发 MaxAge=-1 清除 Refresh Cookie
	pair3, _ := mod.Service().Login(context.Background(), "charlie", "NewStrong#2026", "127.0.0.1", "test")
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+pair3.AccessToken)
	logoutRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected 200 logout, got %d", logoutRec.Code)
	}
	cleared := false
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == "tenon_refresh_token" && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("expected logout to clear refresh cookie with MaxAge=-1")
	}
}
