package identity

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nexxus-io/tenon/errx"
)

const (
	// UserStatusActive 表示用户账号处于正常启用状态。
	UserStatusActive = "active"
	// UserStatusDisabled 表示用户账号处于禁用状态。
	UserStatusDisabled = "disabled"

	// 标准用户管理权限码常量。
	PermUserRead          = "tenon:user:read"
	PermUserCreate        = "tenon:user:create"
	PermUserUpdate        = "tenon:user:update"
	PermUserResetPassword = "tenon:user:reset-password"
)

var (
	ErrUserNotFound         = errx.NotFound("IDENTITY_USER_NOT_FOUND", "用户不存在")
	ErrDuplicateUser        = errx.Conflict("IDENTITY_DUPLICATE_USER", "用户名、邮箱或手机号已存在")
	ErrInvalidCredentials   = errx.Unauthorized("IDENTITY_INVALID_CREDENTIALS", "账号或密码错误")
	ErrUserDisabled         = errx.Forbidden("IDENTITY_USER_DISABLED", "账号已被禁用")
	ErrAccountLocked        = errx.TooManyRequests("IDENTITY_ACCOUNT_LOCKED", "登录失败次数过多，账号已临时锁定")
	ErrWeakPassword         = errx.BadRequest("IDENTITY_WEAK_PASSWORD", "口令不符合安全强度要求")
	ErrInvalidToken         = errx.Unauthorized("IDENTITY_INVALID_TOKEN", "认证令牌无效或已过期")
	ErrTokenReplayed        = errx.Unauthorized("IDENTITY_TOKEN_REPLAYED", "检测到令牌重放，当前会话已强制吊销")
	ErrAuthStoreUnavailable = errx.Unavailable("IDENTITY_STORE_UNAVAILABLE", "认证存储服务不可用")
)

// Principal 表示通过纯 Valkey 鉴权后的调用方身份。
type Principal struct {
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	SessionID string `json:"session_id"`
}

// User 表示权威用户实体。
type User struct {
	ID                 string     `json:"id"`
	UserID             string     `json:"user_id"`
	Username           string     `json:"username"`
	Phone              string     `json:"phone,omitempty"`
	Email              string     `json:"email,omitempty"`
	DisplayName        string     `json:"display_name"`
	PasswordHash       string     `json:"-"`
	Status             string     `json:"status"`
	MustChangePassword bool       `json:"must_change_password"`
	LastLoginAt        *time.Time `json:"last_login_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// LoginLog 表示登录审计记录。
type LoginLog struct {
	ID            string
	UserID        string
	LoginAccount  string
	SessionID     string
	ClientIP      string
	UserAgent     string
	Outcome       string
	FailureReason string
	OccurredAt    time.Time
}

// TokenPair 表示登录或刷新后颁发的一对 Opaque Token。
type TokenPair struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	AccessExp    time.Time `json:"access_expires_at"`
	RefreshExp   time.Time `json:"refresh_expires_at"`
	SessionID    string    `json:"session_id"`
	User         User      `json:"user,omitempty"`
}

// CreateSessionInput 封装创建 Valkey 会话所需参数。
type CreateSessionInput struct {
	SessionID   string
	UserID      string
	Username    string
	AccessHash  string
	RefreshHash string
	AccessExp   time.Time
	RefreshExp  time.Time
	AbsoluteExp time.Time
	CreatedAt   time.Time
	MultiLogin  bool
	ClientIP    string
	UserAgent   string
}

// RotateRefreshInput 封装 Refresh Token 轮换参数。
type RotateRefreshInput struct {
	SessionID       string
	OldRefreshHash  string
	NewAccessHash   string
	NewRefreshHash  string
	AccessExp       time.Time
	RefreshExp      time.Time
	Now             time.Time
	RefreshRotation bool
	ReplayDetection bool
}

// ListUsersQuery 定义用户分页查询条件。
type ListUsersQuery struct {
	Keyword  string
	Status   string
	Page     int
	PageSize int
}

// UpdateUserInput 定义管理员编辑用户基本资料与状态的入参。
type UpdateUserInput struct {
	DisplayName *string `json:"display_name,omitempty"`
	Phone       *string `json:"phone,omitempty"`
	Email       *string `json:"email,omitempty"`
	Status      *string `json:"status,omitempty"`
}

// UserStore 定义权威用户存储接口（PostgreSQL 实现或单测桩）。
type UserStore interface {
	FindByLogin(ctx context.Context, account string) (User, error)
	FindByUserID(ctx context.Context, userID string) (User, error)
	ListUsers(ctx context.Context, q ListUsersQuery) ([]User, int64, error)
	CreateUser(ctx context.Context, u User) error
	UpdateUser(ctx context.Context, u User) error
	UpdatePassword(ctx context.Context, userID, passwordHash string, mustChange bool, updatedAt time.Time) error
	UpdateLastLogin(ctx context.Context, userID string, at time.Time) error
	SetStatus(ctx context.Context, userID, status string, updatedAt time.Time) error
	AppendLoginLog(ctx context.Context, entry LoginLog) error
}

// SessionStore 定义 Valkey DB0 分布式会话存储接口。
type SessionStore interface {
	EnsureControl(ctx context.Context) error
	CreateSession(ctx context.Context, in CreateSessionInput) error
	Authenticate(ctx context.Context, sessionID, accessHash string, now time.Time) (Principal, error)
	RotateRefresh(ctx context.Context, in RotateRefreshInput) (Principal, error)
	RevokeSession(ctx context.Context, userID, sessionID string) error
	RevokeAllSessions(ctx context.Context, userID string) error
	SetUserEnabled(ctx context.Context, userID string, enabled bool) error
	CheckLoginLocked(ctx context.Context, loginAccount string, maxFailed int) (bool, error)
	RecordLoginFailure(ctx context.Context, loginAccount string, lockDuration time.Duration) (int, error)
	ClearLoginFailure(ctx context.Context, loginAccount string) error
}

// AuthzSnapshot 表示供 /api/v1/auth/permissions 返回的只读权限快照。
type AuthzSnapshot struct {
	Roles         []string `json:"roles"`
	Permissions   []string `json:"permissions"`
	OrgIDs        []string `json:"org_ids"`
	PrimaryOrgID  string   `json:"primary_org_id,omitempty"`
	IsSuperAdmin  bool     `json:"is_super_admin"`
	PolicyVersion int64    `json:"policy_version"`
}

// AuthzViewer 解耦 identity 与 authorization 的只读查询端口。
type AuthzViewer interface {
	ViewAuthz(ctx context.Context, userID string) (AuthzSnapshot, error)
}

// Policy 定义认证安全策略。
type Policy struct {
	AccessTTL       time.Duration
	RefreshTTL      time.Duration
	AbsoluteTTL     time.Duration
	MultiLogin      bool
	RefreshRotation bool
	ReplayDetection bool
	MaxFailedLogin  int
	LockDuration    time.Duration
	PasswordMinLen  int
}

// DefaultPolicy 返回推荐的默认安全策略。
func DefaultPolicy() Policy {
	return Policy{
		AccessTTL:       30 * time.Minute,
		RefreshTTL:      7 * 24 * time.Hour,
		AbsoluteTTL:     30 * 24 * time.Hour,
		MultiLogin:      true,
		RefreshRotation: true,
		ReplayDetection: true,
		MaxFailedLogin:  5,
		LockDuration:    15 * time.Minute,
		PasswordMinLen:  8,
	}
}

// Service 实现认证与用户核心业务逻辑。
type Service struct {
	users    UserStore
	sessions SessionStore
	policy   Policy
	nowFn    func() time.Time
}

// NewService 创建认证领域服务。
func NewService(users UserStore, sessions SessionStore, policy Policy) (*Service, error) {
	if users == nil || sessions == nil {
		return nil, errors.New("identity: user store and session store are required")
	}
	def := DefaultPolicy()
	if policy.AccessTTL <= 0 {
		policy.AccessTTL = def.AccessTTL
	}
	if policy.RefreshTTL <= 0 {
		policy.RefreshTTL = def.RefreshTTL
	}
	if policy.AbsoluteTTL <= 0 {
		policy.AbsoluteTTL = def.AbsoluteTTL
	}
	if policy.MaxFailedLogin <= 0 {
		policy.MaxFailedLogin = def.MaxFailedLogin
	}
	if policy.LockDuration <= 0 {
		policy.LockDuration = def.LockDuration
	}
	if policy.PasswordMinLen < 8 {
		policy.PasswordMinLen = def.PasswordMinLen
	}
	return &Service{
		users:    users,
		sessions: sessions,
		policy:   policy,
		nowFn:    func() time.Time { return time.Now().UTC() },
	}, nil
}

// Login 校验口令、记录登录日志并在 Valkey DB0 颁发 Opaque Token 对。
func (s *Service) Login(ctx context.Context, account, plainPassword, clientIP, userAgent string) (TokenPair, error) {
	now := s.nowFn()
	trimmedAccount := strings.TrimSpace(account)
	if trimmedAccount == "" || plainPassword == "" {
		return TokenPair{}, ErrInvalidCredentials
	}

	locked, err := s.sessions.CheckLoginLocked(ctx, trimmedAccount, s.policy.MaxFailedLogin)
	if err != nil {
		return TokenPair{}, err
	}
	if locked {
		s.writeLoginLog(ctx, "", trimmedAccount, "", clientIP, userAgent, "locked", "too_many_failures", now)
		return TokenPair{}, ErrAccountLocked
	}

	user, err := s.users.FindByLogin(ctx, trimmedAccount)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			_, _ = s.sessions.RecordLoginFailure(ctx, trimmedAccount, s.policy.LockDuration)
			s.writeLoginLog(ctx, "", trimmedAccount, "", clientIP, userAgent, "failed", "user_not_found", now)
			return TokenPair{}, ErrInvalidCredentials
		}
		return TokenPair{}, err
	}

	if user.Status != UserStatusActive {
		s.writeLoginLog(ctx, user.UserID, trimmedAccount, "", clientIP, userAgent, "failed", "user_disabled", now)
		return TokenPair{}, ErrUserDisabled
	}

	ok, verifyErr := VerifyPassword(plainPassword, user.PasswordHash)
	if verifyErr != nil || !ok {
		_, _ = s.sessions.RecordLoginFailure(ctx, trimmedAccount, s.policy.LockDuration)
		s.writeLoginLog(ctx, user.UserID, trimmedAccount, "", clientIP, userAgent, "failed", "invalid_password", now)
		return TokenPair{}, ErrInvalidCredentials
	}

	sid, err := NewSessionID()
	if err != nil {
		return TokenPair{}, err
	}
	rawAccess, accessHash, err := NewAccessToken(sid)
	if err != nil {
		return TokenPair{}, err
	}
	rawRefresh, refreshHash, err := NewRefreshToken(sid)
	if err != nil {
		return TokenPair{}, err
	}

	accessExp := now.Add(s.policy.AccessTTL)
	refreshExp := now.Add(s.policy.RefreshTTL)
	absExp := now.Add(s.policy.AbsoluteTTL)

	if err := s.sessions.CreateSession(ctx, CreateSessionInput{
		SessionID:   sid,
		UserID:      user.UserID,
		Username:    user.Username,
		AccessHash:  accessHash,
		RefreshHash: refreshHash,
		AccessExp:   accessExp,
		RefreshExp:  refreshExp,
		AbsoluteExp: absExp,
		CreatedAt:   now,
		MultiLogin:  s.policy.MultiLogin,
		ClientIP:    clientIP,
		UserAgent:   userAgent,
	}); err != nil {
		return TokenPair{}, err
	}

	_ = s.sessions.ClearLoginFailure(ctx, trimmedAccount)
	_ = s.users.UpdateLastLogin(ctx, user.UserID, now)
	s.writeLoginLog(ctx, user.UserID, trimmedAccount, sid, clientIP, userAgent, "success", "", now)

	return TokenPair{
		AccessToken:  rawAccess,
		RefreshToken: rawRefresh,
		AccessExp:    accessExp,
		RefreshExp:   refreshExp,
		SessionID:    sid,
		User:         user,
	}, nil
}

// Authenticate 执行纯 Valkey DB0 鉴权（严禁查询 PostgreSQL，Valkey 故障绝不降级放行）。
func (s *Service) Authenticate(ctx context.Context, rawAccessToken string) (Principal, error) {
	sid, hashHex, ok := ParseAccessToken(strings.TrimSpace(rawAccessToken))
	if !ok {
		return Principal{}, ErrInvalidToken
	}
	return s.sessions.Authenticate(ctx, sid, hashHex, s.nowFn())
}

// Refresh 执行 Refresh Token 轮换与防重放校验。
func (s *Service) Refresh(ctx context.Context, rawRefreshToken string) (TokenPair, error) {
	sid, oldRefreshHash, ok := ParseRefreshToken(strings.TrimSpace(rawRefreshToken))
	if !ok {
		return TokenPair{}, ErrInvalidToken
	}
	now := s.nowFn()
	newAccess, newAccessHash, err := NewAccessToken(sid)
	if err != nil {
		return TokenPair{}, err
	}
	newRefresh, newRefreshHash := rawRefreshToken, oldRefreshHash
	if s.policy.RefreshRotation {
		newRefresh, newRefreshHash, err = NewRefreshToken(sid)
		if err != nil {
			return TokenPair{}, err
		}
	}

	accessExp := now.Add(s.policy.AccessTTL)
	refreshExp := now.Add(s.policy.RefreshTTL)

	_, err = s.sessions.RotateRefresh(ctx, RotateRefreshInput{
		SessionID:       sid,
		OldRefreshHash:  oldRefreshHash,
		NewAccessHash:   newAccessHash,
		NewRefreshHash:  newRefreshHash,
		AccessExp:       accessExp,
		RefreshExp:      refreshExp,
		Now:             now,
		RefreshRotation: s.policy.RefreshRotation,
		ReplayDetection: s.policy.ReplayDetection,
	})
	if err != nil {
		return TokenPair{}, err
	}

	return TokenPair{
		AccessToken:  newAccess,
		RefreshToken: newRefresh,
		AccessExp:    accessExp,
		RefreshExp:   refreshExp,
		SessionID:    sid,
	}, nil
}

// Logout 吊销当前会话。
func (s *Service) Logout(ctx context.Context, principal Principal) error {
	return s.sessions.RevokeSession(ctx, principal.UserID, principal.SessionID)
}

// CreateUser 创建系统用户。
func (s *Service) CreateUser(ctx context.Context, username, plainPassword, displayName, phone, email string) (User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return User{}, errx.BadRequest("IDENTITY_INVALID_USERNAME", "用户名不能为空")
	}
	if err := ValidatePasswordStrength(plainPassword, s.policy.PasswordMinLen); err != nil {
		return User{}, err
	}
	hash, err := HashPassword(plainPassword)
	if err != nil {
		return User{}, err
	}
	id, err := NewHexID()
	if err != nil {
		return User{}, err
	}
	now := s.nowFn()
	u := User{
		ID:           id,
		UserID:       "usr_" + id,
		Username:     username,
		Phone:        strings.TrimSpace(phone),
		Email:        strings.ToLower(strings.TrimSpace(email)),
		DisplayName:  strings.TrimSpace(displayName),
		PasswordHash: hash,
		Status:       UserStatusActive,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.users.CreateUser(ctx, u); err != nil {
		return User{}, err
	}
	return u, nil
}

// GetUser 查询用户详情。
func (s *Service) GetUser(ctx context.Context, userID string) (User, error) {
	return s.users.FindByUserID(ctx, userID)
}

// ListUsers 分页查询用户列表。
func (s *Service) ListUsers(ctx context.Context, q ListUsersQuery) ([]User, int64, error) {
	return s.users.ListUsers(ctx, q)
}

// UpdateUser 管理员编辑用户基本资料与状态；将状态切换为 disabled 时默认同步吊销全部既有活跃会话。
func (s *Service) UpdateUser(ctx context.Context, userID string, in UpdateUserInput) (User, error) {
	user, err := s.users.FindByUserID(ctx, strings.TrimSpace(userID))
	if err != nil {
		return User{}, err
	}

	statusChanged := false
	if in.DisplayName != nil {
		user.DisplayName = strings.TrimSpace(*in.DisplayName)
	}
	if in.Phone != nil {
		user.Phone = strings.TrimSpace(*in.Phone)
	}
	if in.Email != nil {
		user.Email = strings.ToLower(strings.TrimSpace(*in.Email))
	}
	if in.Status != nil {
		st := strings.TrimSpace(*in.Status)
		if st != UserStatusActive && st != UserStatusDisabled {
			return User{}, errx.BadRequest("IDENTITY_INVALID_STATUS", "无效的用户状态")
		}
		if st != user.Status {
			user.Status = st
			statusChanged = true
		}
	}
	user.UpdatedAt = s.nowFn()

	if err := s.users.UpdateUser(ctx, user); err != nil {
		return User{}, err
	}
	if statusChanged {
		if err := s.sessions.SetUserEnabled(ctx, user.UserID, user.Status == UserStatusActive); err != nil {
			return User{}, err
		}
	}
	return user, nil
}

// AdminResetPassword 管理员重置目标用户密码，并强制吊销其全部既有活跃会话。
func (s *Service) AdminResetPassword(ctx context.Context, userID, newPassword string, mustChange bool) error {
	if err := ValidatePasswordStrength(newPassword, s.policy.PasswordMinLen); err != nil {
		return err
	}
	user, err := s.users.FindByUserID(ctx, strings.TrimSpace(userID))
	if err != nil {
		return err
	}
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := s.users.UpdatePassword(ctx, user.UserID, newHash, mustChange, s.nowFn()); err != nil {
		return err
	}
	return s.sessions.RevokeAllSessions(ctx, user.UserID)
}

// SetUserStatus 启用或禁用用户，禁用时同步吊销全部活跃会话。
func (s *Service) SetUserStatus(ctx context.Context, userID, status string) error {
	if status != UserStatusActive && status != UserStatusDisabled {
		return errx.BadRequest("IDENTITY_INVALID_STATUS", "无效的用户状态")
	}
	if err := s.users.SetStatus(ctx, userID, status, s.nowFn()); err != nil {
		return err
	}
	return s.sessions.SetUserEnabled(ctx, userID, status == UserStatusActive)
}

// ChangePassword 修改当前用户密码并吊销所有既有会话。
func (s *Service) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	if err := ValidatePasswordStrength(newPassword, s.policy.PasswordMinLen); err != nil {
		return err
	}
	user, err := s.users.FindByUserID(ctx, userID)
	if err != nil {
		return err
	}
	ok, verifyErr := VerifyPassword(oldPassword, user.PasswordHash)
	if verifyErr != nil || !ok {
		return ErrInvalidCredentials
	}
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := s.users.UpdatePassword(ctx, userID, newHash, false, s.nowFn()); err != nil {
		return err
	}
	return s.sessions.RevokeAllSessions(ctx, userID)
}

func (s *Service) writeLoginLog(ctx context.Context, userID, account, sid, ip, ua, outcome, reason string, at time.Time) {
	id, err := NewHexID()
	if err != nil {
		return
	}
	_ = s.users.AppendLoginLog(ctx, LoginLog{
		ID:            id,
		UserID:        userID,
		LoginAccount:  account,
		SessionID:     sid,
		ClientIP:      ip,
		UserAgent:     ua,
		Outcome:       outcome,
		FailureReason: reason,
		OccurredAt:    at,
	})
}
