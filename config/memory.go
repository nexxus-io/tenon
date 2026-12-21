package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
)

type watcherEntry struct {
	id     uint64
	prefix string
	fn     func(ConfigSource)
}

// MemorySource 是基于纯标准库的并发安全内存配置源，支持点分路径 Sub 切分与热更新 Watch。
type MemorySource struct {
	name string

	mu       sync.RWMutex
	data     map[string]any
	nextID   uint64
	watchers map[uint64]watcherEntry
}

// NewMemorySource 从 map 创建内存配置源。
func NewMemorySource(name string, data map[string]any) *MemorySource {
	if strings.TrimSpace(name) == "" {
		name = "memory"
	}
	return &MemorySource{
		name:     name,
		data:     cloneMap(data),
		watchers: make(map[uint64]watcherEntry),
	}
}

// NewJSONSource 从 JSON 字节流创建内存配置源。
func NewJSONSource(name string, raw []byte) (*MemorySource, error) {
	if strings.TrimSpace(name) == "" {
		name = "json"
	}
	var data map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("config: parse json source %q failed: %w", name, err)
		}
	}
	return NewMemorySource(name, data), nil
}

// Name 返回配置源名称。
func (m *MemorySource) Name() string {
	return m.name
}

// Decode 将完整配置解码覆盖到 target 指针。
func (m *MemorySource) Decode(target any) error {
	return m.decodeAt("", target)
}

// Sub 返回按点分路径切分的子配置视图，与根源共享热更新通知链路。
func (m *MemorySource) Sub(key string) ConfigSource {
	prefix := strings.Trim(strings.TrimSpace(key), ".")
	if prefix == "" {
		return m
	}
	return &subSource{
		root:   m,
		prefix: prefix,
	}
}

// Watch 注册配置变更回调。当 Update 或 UpdateJSON 被调用时触发。
func (m *MemorySource) Watch(ctx context.Context, onChange func(ConfigSource)) (func(), error) {
	return m.watchAt(ctx, "", onChange)
}

// Update 替换内存配置数据并异步/顺序通知所有活跃监听器。
func (m *MemorySource) Update(data map[string]any) {
	m.mu.Lock()
	m.data = cloneMap(data)
	entries := make([]watcherEntry, 0, len(m.watchers))
	for _, w := range m.watchers {
		entries = append(entries, w)
	}
	m.mu.Unlock()

	for _, w := range entries {
		if w.prefix == "" {
			w.fn(m)
		} else {
			w.fn(&subSource{root: m, prefix: w.prefix})
		}
	}
}

// UpdateJSON 使用 JSON 字节流更新配置并触发热更新回调。
func (m *MemorySource) UpdateJSON(raw []byte) error {
	var data map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("config: update json source %q failed: %w", m.name, err)
		}
	}
	m.Update(data)
	return nil
}

func (m *MemorySource) decodeAt(prefix string, target any) error {
	if target == nil {
		return errors.New("config: decode target cannot be nil")
	}
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("config: decode target must be a non-nil pointer")
	}

	m.mu.RLock()
	node, exists := lookupPath(m.data, prefix)
	if !exists || node == nil {
		m.mu.RUnlock()
		return nil
	}
	raw, err := json.Marshal(node)
	m.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("config: marshal node %q failed: %w", prefix, err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("config: unmarshal node %q failed: %w", prefix, err)
	}
	return nil
}

func (m *MemorySource) watchAt(ctx context.Context, prefix string, onChange func(ConfigSource)) (func(), error) {
	if onChange == nil {
		return nil, errors.New("config: watch callback cannot be nil")
	}

	m.mu.Lock()
	m.nextID++
	id := m.nextID
	m.watchers[id] = watcherEntry{
		id:     id,
		prefix: prefix,
		fn:     onChange,
	}
	m.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.watchers, id)
			m.mu.Unlock()
		})
	}

	if ctx != nil && ctx.Done() != nil {
		go func() {
			<-ctx.Done()
			cancel()
		}()
	}

	return cancel, nil
}

type subSource struct {
	root   *MemorySource
	prefix string
}

func (s *subSource) Name() string {
	return s.root.Name() + ":" + s.prefix
}

func (s *subSource) Decode(target any) error {
	return s.root.decodeAt(s.prefix, target)
}

func (s *subSource) Sub(key string) ConfigSource {
	next := strings.Trim(strings.TrimSpace(key), ".")
	if next == "" {
		return s
	}
	return &subSource{
		root:   s.root,
		prefix: s.prefix + "." + next,
	}
}

func (s *subSource) Watch(ctx context.Context, onChange func(ConfigSource)) (func(), error) {
	return s.root.watchAt(ctx, s.prefix, onChange)
}

func lookupPath(root map[string]any, prefix string) (any, bool) {
	if root == nil {
		return nil, false
	}
	if prefix == "" {
		return root, true
	}
	parts := strings.Split(prefix, ".")
	var cur any = root
	for _, p := range parts {
		mp, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		val, exists := mp[p]
		if !exists {
			return nil, false
		}
		cur = val
	}
	return cur, true
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(src)
	if err != nil {
		cp := make(map[string]any, len(src))
		for k, v := range src {
			cp[k] = v
		}
		return cp
	}
	var dst map[string]any
	if err := json.Unmarshal(raw, &dst); err != nil {
		cp := make(map[string]any, len(src))
		for k, v := range src {
			cp[k] = v
		}
		return cp
	}
	return dst
}
