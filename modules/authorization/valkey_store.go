package authorization

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	vk "github.com/valkey-io/valkey-go"
)

// ValkeyAuthzCache 在 Valkey DB0 下实现用户授权快照缓存与 policyVersion / policyState 热同步协议。
type ValkeyAuthzCache struct {
	client vk.Client
	prefix string
	ttl    time.Duration
}

// NewValkeyAuthzCache 创建 Valkey 授权缓存，默认前缀为 "tenon:"，默认 TTL 10 分钟。
func NewValkeyAuthzCache(client vk.Client, keyPrefix string, ttl time.Duration) (*ValkeyAuthzCache, error) {
	if client == nil {
		return nil, errors.New("authorization: valkey client is required")
	}
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "tenon:"
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &ValkeyAuthzCache{client: client, prefix: keyPrefix, ttl: ttl}, nil
}

func (s *ValkeyAuthzCache) controlKey() string { return s.prefix + "{auth}:control" }
func (s *ValkeyAuthzCache) authzKey(userID string) string {
	return s.prefix + "{auth}:authz:" + userID
}

var ensureControlLua = vk.NewLuaScript(`
redis.call('HSETNX', KEYS[1], 'storeEpoch', '1')
redis.call('HSETNX', KEYS[1], 'policyVersion', '1')
redis.call('HSETNX', KEYS[1], 'policyState', 'ready')
local state = redis.call('HGET', KEYS[1], 'policyState')
if state == 'updating' then
	return 'UPDATING'
end
if state ~= 'ready' and state ~= 'active' then
	return 'UNAVAILABLE'
end
return 'OK'
`)

// EnsureControl 校验 `{auth}:control` 是否处于可用状态。
func (s *ValkeyAuthzCache) EnsureControl(ctx context.Context) error {
	if s == nil || s.client == nil {
		return ErrAuthzStoreUnavailable
	}
	res, err := ensureControlLua.Exec(ctx, s.client, []string{s.controlKey()}, nil).ToString()
	if err != nil {
		return ErrAuthzStoreUnavailable
	}
	switch res {
	case "OK":
		return nil
	case "UPDATING":
		return ErrAuthPolicyUpdating
	default:
		return ErrAuthzStoreUnavailable
	}
}

var getAuthzLua = vk.NewLuaScript(`
local state = redis.call('HGET', KEYS[1], 'policyState')
if state == 'updating' then
	return {'UPDATING'}
end
if state ~= 'ready' and state ~= 'active' then
	return {'UNAVAILABLE'}
end
local ver = redis.call('HGET', KEYS[1], 'policyVersion') or '1'
local payload = redis.call('GET', KEYS[2])
if not payload then
	return {'MISS', ver}
end
return {'HIT', ver, payload}
`)

// GetAuthz 原子读取控制面 policyVersion 与用户授权缓存快照。
func (s *ValkeyAuthzCache) GetAuthz(ctx context.Context, userID string) (AuthzContext, int64, bool, error) {
	if s == nil || s.client == nil {
		return AuthzContext{}, 0, false, ErrAuthzStoreUnavailable
	}
	arr, err := getAuthzLua.Exec(ctx, s.client, []string{s.controlKey(), s.authzKey(userID)}, nil).AsStrSlice()
	if err != nil || len(arr) == 0 {
		return AuthzContext{}, 0, false, ErrAuthzStoreUnavailable
	}
	switch arr[0] {
	case "UPDATING":
		return AuthzContext{}, 0, false, ErrAuthPolicyUpdating
	case "MISS":
		ver, _ := strconv.ParseInt(arr[1], 10, 64)
		return AuthzContext{}, ver, false, nil
	case "HIT":
		if len(arr) < 3 {
			return AuthzContext{}, 0, false, ErrAuthzStoreUnavailable
		}
		ver, _ := strconv.ParseInt(arr[1], 10, 64)
		var az AuthzContext
		if err := json.Unmarshal([]byte(arr[2]), &az); err != nil {
			return AuthzContext{}, ver, false, nil
		}
		if az.PolicyVersion != ver {
			return AuthzContext{}, ver, false, nil
		}
		return az, ver, true, nil
	default:
		return AuthzContext{}, 0, false, ErrAuthzStoreUnavailable
	}
}

// SetAuthz 写入用户授权快照缓存。
func (s *ValkeyAuthzCache) SetAuthz(ctx context.Context, userID string, az AuthzContext) error {
	if s == nil || s.client == nil {
		return ErrAuthzStoreUnavailable
	}
	raw, err := json.Marshal(az)
	if err != nil {
		return err
	}
	return s.client.Do(ctx, s.client.B().Set().Key(s.authzKey(userID)).Value(string(raw)).Px(s.ttl).Build()).Error()
}

// InvalidateUsers 精确删除指定用户的授权缓存。
func (s *ValkeyAuthzCache) InvalidateUsers(ctx context.Context, userIDs ...string) error {
	if s == nil || s.client == nil {
		return ErrAuthzStoreUnavailable
	}
	keys := make([]string, 0, len(userIDs))
	for _, uid := range userIDs {
		if trimmed := strings.TrimSpace(uid); trimmed != "" {
			keys = append(keys, s.authzKey(trimmed))
		}
	}
	if len(keys) == 0 {
		return nil
	}
	if err := s.client.Do(ctx, s.client.B().Del().Key(keys...).Build()).Error(); err != nil {
		return ErrAuthzStoreUnavailable
	}
	return nil
}

// BumpPolicyVersion 执行安全策略热同步：递增 policyVersion 并恢复 policyState=ready。
func (s *ValkeyAuthzCache) BumpPolicyVersion(ctx context.Context) (int64, error) {
	if s == nil || s.client == nil {
		return 0, ErrAuthzStoreUnavailable
	}
	ver, err := s.client.Do(ctx, s.client.B().Hincrby().Key(s.controlKey()).Field("policyVersion").Increment(1).Build()).ToInt64()
	if err != nil {
		return 0, ErrAuthzStoreUnavailable
	}
	if err := s.client.Do(ctx, s.client.B().Hset().Key(s.controlKey()).FieldValue().FieldValue("policyState", "ready").Build()).Error(); err != nil {
		return 0, ErrAuthzStoreUnavailable
	}
	return ver, nil
}
