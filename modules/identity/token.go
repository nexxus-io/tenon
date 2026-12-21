package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	// AccessTokenPrefix 访问令牌固定前缀（Opaque Token）。
	AccessTokenPrefix = "ka1"
	// RefreshTokenPrefix 刷新令牌固定前缀（Opaque Token）。
	RefreshTokenPrefix = "kr1"
	secretByteLen      = 32
)

// NewHexID 生成 32 位无连字符小写十六进制 UUID。
func NewHexID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// NewSessionID 生成 32 位无连字符小写十六进制会话 ID。
func NewSessionID() (string, error) {
	return NewHexID()
}

// NewAccessToken 生成不透明访问令牌（ka1.<sid>.<secret>）及其 SHA-256 十六进制摘要。
func NewAccessToken(sessionID string) (raw string, hashHex string, err error) {
	return newOpaqueToken(AccessTokenPrefix, sessionID)
}

// NewRefreshToken 生成不透明刷新令牌（kr1.<sid>.<secret>）及其 SHA-256 十六进制摘要。
func NewRefreshToken(sessionID string) (raw string, hashHex string, err error) {
	return newOpaqueToken(RefreshTokenPrefix, sessionID)
}

func newOpaqueToken(prefix, sessionID string) (string, string, error) {
	if !IsValidHexID(sessionID) {
		return "", "", errors.New("identity: invalid session id")
	}
	secret := make([]byte, secretByteLen)
	if _, err := rand.Read(secret); err != nil {
		return "", "", err
	}
	raw := prefix + "." + sessionID + "." + base64.RawURLEncoding.EncodeToString(secret)
	return raw, HashToken(raw), nil
}

// ParseAccessToken 校验访问令牌格式并返回会话 ID 与 SHA-256 摘要。
func ParseAccessToken(raw string) (sessionID string, hashHex string, ok bool) {
	return parseOpaqueToken(AccessTokenPrefix, raw)
}

// ParseRefreshToken 校验刷新令牌格式并返回会话 ID 与 SHA-256 摘要。
func ParseRefreshToken(raw string) (sessionID string, hashHex string, ok bool) {
	return parseOpaqueToken(RefreshTokenPrefix, raw)
}

func parseOpaqueToken(expectedPrefix, raw string) (string, string, bool) {
	if len(raw) < 40 || len(raw) > 256 {
		return "", "", false
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] != expectedPrefix {
		return "", "", false
	}
	if !IsValidHexID(parts[1]) {
		return "", "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(decoded) != secretByteLen {
		return "", "", false
	}
	return parts[1], HashToken(raw), true
}

// HashToken 计算原始令牌的小写 SHA-256 十六进制摘要。
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// EqualHash 以常量时间比对两个 64 位 SHA-256 十六进制摘要。
func EqualHash(a, b string) bool {
	if len(a) != 64 || len(b) != 64 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// IsValidHexID 校验是否为 32 位小写十六进制标识。
func IsValidHexID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
