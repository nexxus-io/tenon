// Package yamlconfig 提供 Tenon 的本地 YAML/JSON 文件配置源 Starter，
// 实现 config.ConfigSource、tenon.Module 与 HealthChecker，支持 Sub() 切分与可选文件热重载。
package yamlconfig

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/nexxus-io/tenon/config"
)

// Config 定义本地文件配置源 Starter 的配置结构。
type Config struct {
	InstanceName  string        `json:"instance_name"`
	FilePath      string        `json:"file_path"`
	Format        string        `json:"format"`
	WatchInterval time.Duration `json:"watch_interval"`
}

// DefaultConfig 返回 yamlconfig 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:  "yamlconfig",
		WatchInterval: 0,
	}
}

// Validate 执行 Fail-Fast 校验：FilePath 必填且 Format 必须合法。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("yamlconfig: instance_name cannot be empty")
	}
	if strings.TrimSpace(c.FilePath) == "" {
		return errors.New("yamlconfig: file_path is required")
	}
	if f := strings.ToLower(strings.TrimSpace(c.Format)); f != "" && f != "yaml" && f != "yml" && f != "json" {
		return fmt.Errorf("yamlconfig: unsupported format %q (allowed: yaml, yml, json)", c.Format)
	}
	if c.WatchInterval < 0 {
		return errors.New("yamlconfig: watch_interval cannot be negative")
	}
	return nil
}

// Option 定义 yamlconfig Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithFilePath(path string) Option {
	return func(c *Config) { c.FilePath = strings.TrimSpace(path) }
}

func WithFormat(format string) Option {
	return func(c *Config) { c.Format = strings.TrimSpace(format) }
}

func WithWatchInterval(d time.Duration) Option {
	return func(c *Config) { c.WatchInterval = d }
}

// Starter 是本地 YAML/JSON 文件配置源，实现 config.ConfigSource、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg Config
	mem *config.MemorySource

	mu       sync.Mutex
	started  bool
	lastHash [32]byte
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// New 通过三层配置覆盖创建 yamlconfig Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	return &Starter{
		cfg: cfg,
		mem: config.NewMemorySource(cfg.InstanceName, nil),
	}, nil
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	return s.cfg
}

// Name 实现 tenon.Module 与 config.ConfigSource 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Decode 实现 config.ConfigSource 接口。
func (s *Starter) Decode(target any) error {
	return s.mem.Decode(target)
}

// Sub 实现 config.ConfigSource 接口，支持多实例路径切分。
func (s *Starter) Sub(key string) config.ConfigSource {
	return s.mem.Sub(key)
}

// Watch 实现 config.ConfigSource 接口，监听文件变更热更新。
func (s *Starter) Watch(ctx context.Context, onChange func(config.ConfigSource)) (func(), error) {
	return s.mem.Watch(ctx, onChange)
}

// Init 校验配置与目标文件可读性。
func (s *Starter) Init(context.Context) error {
	if err := s.cfg.Validate(); err != nil {
		return err
	}
	if _, err := os.Stat(s.cfg.FilePath); err != nil {
		return fmt.Errorf("yamlconfig: stat %q failed: %w", s.cfg.FilePath, err)
	}
	return nil
}

// Start 加载初始配置文件；若 WatchInterval > 0 则启动后台文件变更轮询。
func (s *Starter) Start(context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("yamlconfig: starter already started")
	}
	s.mu.Unlock()

	if err := s.Reload(); err != nil {
		return err
	}

	s.mu.Lock()
	s.started = true
	if s.cfg.WatchInterval > 0 {
		watchCtx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		s.wg.Add(1)
		go s.watchLoop(watchCtx)
	}
	s.mu.Unlock()
	return nil
}

// Reload 手动从磁盘重新读取并解析配置文件；内容有变化时自动通知全部 Watch 监听器。
func (s *Starter) Reload() error {
	raw, err := os.ReadFile(s.cfg.FilePath)
	if err != nil {
		return fmt.Errorf("yamlconfig: read %q failed: %w", s.cfg.FilePath, err)
	}
	parsed, err := parseFile(s.detectFormat(), raw)
	if err != nil {
		return fmt.Errorf("yamlconfig: parse %q failed: %w", s.cfg.FilePath, err)
	}
	sum := sha256.Sum256(raw)

	s.mu.Lock()
	changed := sum != s.lastHash || !s.started
	s.lastHash = sum
	s.mu.Unlock()

	if changed {
		s.mem.Update(parsed)
	}
	return nil
}

// Stop 幂等停止后台文件热重载轮询并等待 goroutine 退出。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	cancel := s.cancel
	s.cancel = nil
	s.started = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
	return nil
}

// HealthCheck 校验已启动状态及配置文件存在性。
func (s *Starter) HealthCheck(context.Context) error {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		return errors.New("yamlconfig: starter not started")
	}
	if _, err := os.Stat(s.cfg.FilePath); err != nil {
		return fmt.Errorf("yamlconfig: config file unavailable: %w", err)
	}
	return nil
}

func (s *Starter) watchLoop(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(s.cfg.WatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.Reload()
		}
	}
}

func (s *Starter) detectFormat() string {
	if f := strings.ToLower(strings.TrimSpace(s.cfg.Format)); f != "" {
		return f
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(s.cfg.FilePath), "."))
	if ext == "json" {
		return "json"
	}
	return "yaml"
}

func parseFile(format string, raw []byte) (map[string]any, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	if format == "json" {
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		if out == nil {
			return map[string]any{}, nil
		}
		return out, nil
	}
	var node any
	if err := yaml.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	if node == nil {
		return map[string]any{}, nil
	}
	out, ok := normalizeYAML(node).(map[string]any)
	if !ok {
		return nil, errors.New("yaml root must be a mapping")
	}
	return out, nil
}

func normalizeYAML(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		res := make(map[string]any, len(typed))
		for k, val := range typed {
			res[k] = normalizeYAML(val)
		}
		return res
	case map[any]any:
		res := make(map[string]any, len(typed))
		for k, val := range typed {
			res[fmt.Sprint(k)] = normalizeYAML(val)
		}
		return res
	case []any:
		res := make([]any, len(typed))
		for i, val := range typed {
			res[i] = normalizeYAML(val)
		}
		return res
	default:
		return v
	}
}
