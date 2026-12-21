package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	vk "github.com/valkey-io/valkey-go"
)

// ValkeySessionStore 在 Valkey DB0 下基于共享 Hash Tag `{auth}` 与 Lua 脚本实现原子会话、
// Opaque Token 轮换、重放检测与登录防暴力破解。
type ValkeySessionStore struct {
	client vk.Client
	prefix string
}

// NewValkeySessionStore 创建 Valkey DB0 会话存储，默认 Key 前缀为 "tenon:"。
func NewValkeySessionStore(client vk.Client, keyPrefix string) (*ValkeySessionStore, error) {
	if client == nil {
		return nil, errors.New("identity: valkey client is required")
	}
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "tenon:"
	}
	return &ValkeySessionStore{client: client, prefix: keyPrefix}, nil
}

func (s *ValkeySessionStore) controlKey() string { return s.prefix + "{auth}:control" }
func (s *ValkeySessionStore) userKey(userID string) string {
	return s.prefix + "{auth}:user:" + userID
}
func (s *ValkeySessionStore) sessionKey(sid string) string {
	return s.prefix + "{auth}:session:" + sid
}
func (s *ValkeySessionStore) userSessionsKey(userID string) string {
	return s.prefix + "{auth}:user:sessions:" + userID
}
func (s *ValkeySessionStore) refreshUsedKey(sid, tokenHash string) string {
	return s.prefix + "{auth}:refresh:used:" + sid + ":" + tokenHash
}
func (s *ValkeySessionStore) loginFailKey(login string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(login))))
	return s.prefix + "{auth}:login:fail:" + hex.EncodeToString(sum[:16])
}

var ensureControlLua = vk.NewLuaScript(`
redis.call('HSETNX', KEYS[1], 'storeEpoch', '1')
redis.call('HSETNX', KEYS[1], 'policyVersion', '1')
redis.call('HSETNX', KEYS[1], 'policyState', 'active')
local state = redis.call('HGET', KEYS[1], 'policyState')
if state ~= 'active' and state ~= 'ready' then
	return 'UNAVAILABLE'
end
return 'OK'
`)

// EnsureControl 初始化并校验 `{auth}:control` 控制面状态。
func (s *ValkeySessionStore) EnsureControl(ctx context.Context) error {
	if s == nil || s.client == nil {
		return ErrAuthStoreUnavailable
	}
	res, err := ensureControlLua.Exec(ctx, s.client, []string{s.controlKey()}, nil).ToString()
	if err != nil || res != "OK" {
		return ErrAuthStoreUnavailable
	}
	return nil
}

var createSessionLua = vk.NewLuaScript(`
local state = redis.call('HGET', KEYS[1], 'policyState')
if state ~= 'active' and state ~= 'ready' then
	return 'UNAVAILABLE'
end
redis.call('HSETNX', KEYS[2], 'userId', ARGV[2])
redis.call('HSETNX', KEYS[2], 'enabled', '1')
redis.call('HSETNX', KEYS[2], 'sessionEpoch', '1')
if redis.call('HGET', KEYS[2], 'enabled') ~= '1' then
	return 'DISABLED'
end
local epoch = redis.call('HGET', KEYS[2], 'sessionEpoch')
if ARGV[11] == '0' then
	local existing = redis.call('SMEMBERS', KEYS[4])
	for _, oldSid in ipairs(existing) do
		redis.call('DEL', ARGV[12] .. oldSid)
	end
	redis.call('DEL', KEYS[4])
end
redis.call('HSET', KEYS[3],
	'sid', ARGV[1],
	'userId', ARGV[2],
	'username', ARGV[3],
	'sessionEpoch', epoch,
	'accessHash', ARGV[4],
	'refreshHash', ARGV[5],
	'accessExp', ARGV[6],
	'refreshExp', ARGV[7],
	'absoluteExp', ARGV[8],
	'createdAt', ARGV[9],
	'clientIP', ARGV[13],
	'userAgent', ARGV[14],
	'revoked', '0'
)
redis.call('PEXPIRE', KEYS[3], tonumber(ARGV[10]))
redis.call('SADD', KEYS[4], ARGV[1])
redis.call('PEXPIRE', KEYS[4], tonumber(ARGV[10]))
return 'OK'
`)

// CreateSession 原子创建会话并按 MultiLogin 策略决定是否踢出旧会话。
func (s *ValkeySessionStore) CreateSession(ctx context.Context, in CreateSessionInput) error {
	if s == nil || s.client == nil {
		return ErrAuthStoreUnavailable
	}
	ttlMs := max(time.Until(in.AbsoluteExp).Milliseconds(), 1000)
	multiFlag := "0"
	if in.MultiLogin {
		multiFlag = "1"
	}
	res, err := createSessionLua.Exec(
		ctx,
		s.client,
		[]string{s.controlKey(), s.userKey(in.UserID), s.sessionKey(in.SessionID), s.userSessionsKey(in.UserID)},
		[]string{
			in.SessionID,
			in.UserID,
			in.Username,
			in.AccessHash,
			in.RefreshHash,
			strconv.FormatInt(in.AccessExp.Unix(), 10),
			strconv.FormatInt(in.RefreshExp.Unix(), 10),
			strconv.FormatInt(in.AbsoluteExp.Unix(), 10),
			strconv.FormatInt(in.CreatedAt.Unix(), 10),
			strconv.FormatInt(ttlMs, 10),
			multiFlag,
			s.prefix + "{auth}:session:",
			in.ClientIP,
			in.UserAgent,
		},
	).ToString()
	if err != nil {
		return ErrAuthStoreUnavailable
	}
	switch res {
	case "OK":
		return nil
	case "DISABLED":
		return ErrUserDisabled
	default:
		return ErrAuthStoreUnavailable
	}
}

var authenticateLua = vk.NewLuaScript(`
local state = redis.call('HGET', KEYS[1], 'policyState')
if state ~= 'active' and state ~= 'ready' then
	return {'UNAVAILABLE'}
end
if redis.call('EXISTS', KEYS[2]) == 0 then
	return {'INVALID'}
end
local vals = redis.call('HMGET', KEYS[2], 'userId', 'username', 'sessionEpoch', 'accessHash', 'accessExp', 'absoluteExp', 'revoked')
local userId = vals[1]
local username = vals[2] or ''
local sessEpoch = vals[3] or ''
local accessHash = vals[4] or ''
local accessExp = tonumber(vals[5] or '0')
local absExp = tonumber(vals[6] or '0')
local revoked = vals[7] or '1'
local now = tonumber(ARGV[2])
if revoked ~= '0' or accessHash ~= ARGV[1] or now > accessExp or now > absExp then
	return {'INVALID'}
end
local uKey = ARGV[3] .. userId
local uVals = redis.call('HMGET', uKey, 'enabled', 'sessionEpoch')
if uVals[1] ~= '1' or uVals[2] ~= sessEpoch then
	return {'INVALID'}
end
return {'OK', userId, username}
`)

// Authenticate 纯 Valkey DB0 原子鉴权，绝不查询 PostgreSQL；Valkey 异常时绝不降级放行。
func (s *ValkeySessionStore) Authenticate(ctx context.Context, sessionID, accessHash string, now time.Time) (Principal, error) {
	if s == nil || s.client == nil {
		return Principal{}, ErrAuthStoreUnavailable
	}
	arr, err := authenticateLua.Exec(
		ctx,
		s.client,
		[]string{s.controlKey(), s.sessionKey(sessionID)},
		[]string{accessHash, strconv.FormatInt(now.Unix(), 10), s.prefix + "{auth}:user:"},
	).AsStrSlice()
	if err != nil || len(arr) == 0 {
		return Principal{}, ErrAuthStoreUnavailable
	}
	switch arr[0] {
	case "OK":
		if len(arr) < 3 {
			return Principal{}, ErrAuthStoreUnavailable
		}
		return Principal{
			UserID:    arr[1],
			Username:  arr[2],
			SessionID: sessionID,
		}, nil
	case "INVALID":
		return Principal{}, ErrInvalidToken
	default:
		return Principal{}, ErrAuthStoreUnavailable
	}
}

var rotateRefreshLua = vk.NewLuaScript(`
local state = redis.call('HGET', KEYS[1], 'policyState')
if state ~= 'active' and state ~= 'ready' then
	return {'UNAVAILABLE'}
end
if ARGV[8] == '1' and redis.call('EXISTS', KEYS[3]) == 1 then
	redis.call('DEL', KEYS[2])
	return {'REPLAY'}
end
if redis.call('EXISTS', KEYS[2]) == 0 then
	return {'INVALID'}
end
local vals = redis.call('HMGET', KEYS[2], 'userId', 'username', 'sessionEpoch', 'refreshHash', 'refreshExp', 'absoluteExp', 'revoked')
local userId = vals[1]
local username = vals[2] or ''
local sessEpoch = vals[3] or ''
local curRefresh = vals[4] or ''
local refreshExp = tonumber(vals[5] or '0')
local absExp = tonumber(vals[6] or '0')
local revoked = vals[7] or '1'
local now = tonumber(ARGV[2])
if revoked ~= '0' or curRefresh ~= ARGV[1] or now > refreshExp or now > absExp then
	return {'INVALID'}
end
local uKey = ARGV[9] .. userId
local uVals = redis.call('HMGET', uKey, 'enabled', 'sessionEpoch')
if uVals[1] ~= '1' or uVals[2] ~= sessEpoch then
	return {'INVALID'}
end
if ARGV[7] == '1' then
	redis.call('SET', KEYS[3], '1', 'PX', tonumber(ARGV[6]))
end
redis.call('HSET', KEYS[2],
	'accessHash', ARGV[3],
	'refreshHash', ARGV[4],
	'accessExp', ARGV[5],
	'refreshExp', ARGV[10]
)
redis.call('PEXPIRE', KEYS[2], tonumber(ARGV[6]))
return {'OK', userId, username}
`)

// RotateRefresh 原子执行 Refresh Token 轮换；若检测到旧刷新令牌被重放则立即吊销整个会话。
func (s *ValkeySessionStore) RotateRefresh(ctx context.Context, in RotateRefreshInput) (Principal, error) {
	if s == nil || s.client == nil {
		return Principal{}, ErrAuthStoreUnavailable
	}
	rotFlag := "0"
	if in.RefreshRotation {
		rotFlag = "1"
	}
	replayFlag := "0"
	if in.ReplayDetection {
		replayFlag = "1"
	}
	ttlMs := max(in.RefreshExp.Sub(in.Now).Milliseconds(), 1000)

	arr, err := rotateRefreshLua.Exec(
		ctx,
		s.client,
		[]string{s.controlKey(), s.sessionKey(in.SessionID), s.refreshUsedKey(in.SessionID, in.OldRefreshHash)},
		[]string{
			in.OldRefreshHash,
			strconv.FormatInt(in.Now.Unix(), 10),
			in.NewAccessHash,
			in.NewRefreshHash,
			strconv.FormatInt(in.AccessExp.Unix(), 10),
			strconv.FormatInt(ttlMs, 10),
			rotFlag,
			replayFlag,
			s.prefix + "{auth}:user:",
			strconv.FormatInt(in.RefreshExp.Unix(), 10),
		},
	).AsStrSlice()
	if err != nil || len(arr) == 0 {
		return Principal{}, ErrAuthStoreUnavailable
	}
	switch arr[0] {
	case "OK":
		if len(arr) < 3 {
			return Principal{}, ErrAuthStoreUnavailable
		}
		return Principal{UserID: arr[1], Username: arr[2], SessionID: in.SessionID}, nil
	case "REPLAY":
		return Principal{}, ErrTokenReplayed
	case "INVALID":
		return Principal{}, ErrInvalidToken
	default:
		return Principal{}, ErrAuthStoreUnavailable
	}
}

// RevokeSession 吊销单个会话。
func (s *ValkeySessionStore) RevokeSession(ctx context.Context, userID, sessionID string) error {
	if s == nil || s.client == nil {
		return ErrAuthStoreUnavailable
	}
	if err := s.client.Do(ctx, s.client.B().Del().Key(s.sessionKey(sessionID)).Build()).Error(); err != nil {
		return ErrAuthStoreUnavailable
	}
	if userID != "" {
		_ = s.client.Do(ctx, s.client.B().Srem().Key(s.userSessionsKey(userID)).Member(sessionID).Build()).Error()
	}
	return nil
}

// RevokeAllSessions 递增用户 sessionEpoch 并删除全部活跃会话。
func (s *ValkeySessionStore) RevokeAllSessions(ctx context.Context, userID string) error {
	if s == nil || s.client == nil {
		return ErrAuthStoreUnavailable
	}
	if err := s.client.Do(ctx, s.client.B().Hincrby().Key(s.userKey(userID)).Field("sessionEpoch").Increment(1).Build()).Error(); err != nil {
		return ErrAuthStoreUnavailable
	}
	sids, err := s.client.Do(ctx, s.client.B().Smembers().Key(s.userSessionsKey(userID)).Build()).AsStrSlice()
	if err == nil && len(sids) > 0 {
		keys := make([]string, 0, len(sids)+1)
		for _, sid := range sids {
			keys = append(keys, s.sessionKey(sid))
		}
		keys = append(keys, s.userSessionsKey(userID))
		_ = s.client.Do(ctx, s.client.B().Del().Key(keys...).Build()).Error()
	}
	return nil
}

// SetUserEnabled 同步用户启用/禁用状态到 Valkey DB0。
func (s *ValkeySessionStore) SetUserEnabled(ctx context.Context, userID string, enabled bool) error {
	if s == nil || s.client == nil {
		return ErrAuthStoreUnavailable
	}
	val := "0"
	if enabled {
		val = "1"
	}
	if err := s.client.Do(ctx, s.client.B().Hset().Key(s.userKey(userID)).FieldValue().FieldValue("enabled", val).Build()).Error(); err != nil {
		return ErrAuthStoreUnavailable
	}
	if !enabled {
		return s.RevokeAllSessions(ctx, userID)
	}
	return nil
}

// CheckLoginLocked 检查账号是否处于登录失败锁定状态。
func (s *ValkeySessionStore) CheckLoginLocked(ctx context.Context, loginAccount string, maxFailed int) (bool, error) {
	if s == nil || s.client == nil {
		return false, ErrAuthStoreUnavailable
	}
	if maxFailed <= 0 {
		return false, nil
	}
	val, err := s.client.Do(ctx, s.client.B().Get().Key(s.loginFailKey(loginAccount)).Build()).ToInt64()
	if err != nil {
		if vk.IsValkeyNil(err) {
			return false, nil
		}
		return false, ErrAuthStoreUnavailable
	}
	return int(val) >= maxFailed, nil
}

// RecordLoginFailure 记录一次登录失败并设置锁定窗口 TTL。
func (s *ValkeySessionStore) RecordLoginFailure(ctx context.Context, loginAccount string, lockDuration time.Duration) (int, error) {
	if s == nil || s.client == nil {
		return 0, ErrAuthStoreUnavailable
	}
	key := s.loginFailKey(loginAccount)
	n, err := s.client.Do(ctx, s.client.B().Incr().Key(key).Build()).ToInt64()
	if err != nil {
		return 0, ErrAuthStoreUnavailable
	}
	if lockDuration > 0 {
		_ = s.client.Do(ctx, s.client.B().Pexpire().Key(key).Milliseconds(lockDuration.Milliseconds()).Build()).Error()
	}
	return int(n), nil
}

// ClearLoginFailure 登录成功后清除失败计数。
func (s *ValkeySessionStore) ClearLoginFailure(ctx context.Context, loginAccount string) error {
	if s == nil || s.client == nil {
		return ErrAuthStoreUnavailable
	}
	_ = s.client.Do(ctx, s.client.B().Del().Key(s.loginFailKey(loginAccount)).Build()).Error()
	return nil
}
