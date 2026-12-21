package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
