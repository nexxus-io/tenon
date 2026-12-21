package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Duration 包装标准 time.Duration，支持在 JSON / YAML 配置中以人类可读字符串（如 "5s"、"15m"）
// 或整数纳秒（如 5000000000）形式解码，同时保持零外部依赖。
type Duration time.Duration

// Std 返回底层标准 time.Duration。
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

// String 返回标准时长字符串表示。
func (d Duration) String() string {
	return time.Duration(d).String()
}

// MarshalJSON 将 Duration 编码为 JSON 字符串（如 "5s"）。
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON 支持从 JSON 字符串（"5s"、"15m"）、整数纳秒或 null 解码。
func (d *Duration) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*d = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("config: invalid duration string: %w", err)
		}
		return d.parseString(s)
	}
	var ns int64
	if err := json.Unmarshal(trimmed, &ns); err != nil {
		return fmt.Errorf("config: duration must be a string (e.g. \"5s\") or integer nanoseconds: %w", err)
	}
	*d = Duration(ns)
	return nil
}

// MarshalText 实现 encoding.TextMarshaler，便于 YAML / 文本序列化。
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// UnmarshalText 实现 encoding.TextUnmarshaler，支持从纯文本时长字符串解码。
func (d *Duration) UnmarshalText(text []byte) error {
	return d.parseString(string(text))
}

func (d *Duration) parseString(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("config: invalid duration %q: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}
