package config

import (
	"fmt"
	"sort"
	"strings"
)

// SubKeys 返回 src 下指定 section（为空时取根节点）的直属子节点键名，按字典序排列。
// 当 section 在配置中不存在或 src 为 nil 时，返回空切片 []string{}, nil（由调用方决定是否 Fail-Fast）；
// 仅当目标节点不是 map/object 或底层解码失败时返回错误。
func SubKeys(src ConfigSource, section string) ([]string, error) {
	if src == nil {
		return []string{}, nil
	}

	target := src
	trimmed := strings.Trim(strings.TrimSpace(section), ".")
	if trimmed != "" {
		target = src.Sub(trimmed)
	}

	var raw any
	if err := target.Decode(&raw); err != nil {
		return nil, fmt.Errorf("config: read subkeys for %q failed: %w", trimmed, err)
	}
	if raw == nil {
		return []string{}, nil
	}

	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("config: section %q is not an object (got %T)", trimmed, raw)
	}

	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}
