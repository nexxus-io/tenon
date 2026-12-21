// Package nacos 提供 Tenon 的 Nacos 配置中心 Starter，实现 config.ConfigSource、tenon.Module 与 HealthChecker。
package nacos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"gopkg.in/yaml.v3"

	"github.com/nexxus-io/tenon/config"
)

const (
	FormatYAML = "yaml"
	FormatJSON = "json"
)

// Config 定义 Nacos Starter 的配置结构。
type Config struct {
	InstanceName        string        `json:"instance_name"`
	ServerAddrs         []string      `json:"server_addrs"`
	NamespaceID         string        `json:"namespace_id"`
	Group               string        `json:"group"`
	DataID              string        `json:"data_id"`
	Format              string        `json:"format"`
	Username            string        `json:"username"`
	Password            string        `json:"password"`
	AccessKey           string        `json:"access_key"`
	SecretKey           string        `json:"secret_key"`
	Timeout             config.Duration `json:"timeout"`
	LogDir              string        `json:"log_dir"`
	CacheDir            string        `json:"cache_dir"`
	LogLevel            string        `json:"log_level"`
	NotLoadCacheAtStart bool          `json:"not_load_cache_at_start"`
}

// DefaultConfig 返回 Nacos Starter 内置默认配置。
// 默认将 LogDir 与 CacheDir 指向系统临时目录，避免污染项目根目录。
func DefaultConfig() Config {
	baseTmp := filepath.Join(os.TempDir(), "tenon-nacos")
	return Config{
		InstanceName:        "nacos",
		Group:               "DEFAULT_GROUP",
		Format:              FormatYAML,
		Timeout:             config.Duration(5 * time.Second),
		LogDir:              filepath.Join(baseTmp, "log"),
		CacheDir:            filepath.Join(baseTmp, "cache"),
		LogLevel:            "warn",
		NotLoadCacheAtStart: true,
	}
}

// Validate 执行 Fail-Fast 校验：ServerAddrs 与 DataID 缺失时立即报错，绝不静默回退 127.0.0.1。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("nacos: instance_name cannot be empty")
	}
	if len(c.ServerAddrs) == 0 {
		return errors.New("nacos: server_addrs is required")
	}
	for _, addr := range c.ServerAddrs {
		if _, err := parseServerConfig(addr); err != nil {
			return err
		}
	}
	if strings.TrimSpace(c.DataID) == "" {
		return errors.New("nacos: data_id is required")
	}
	if strings.TrimSpace(c.Group) == "" {
		return errors.New("nacos: group cannot be empty")
	}
	format := normalizeFormat(c.Format)
	if format != FormatYAML && format != FormatJSON {
		return fmt.Errorf("nacos: unsupported format %q (allowed: yaml, json)", c.Format)
	}
	if c.Timeout.Std() <= 0 {
		return errors.New("nacos: timeout must be positive")
	}
	return nil
}

// Option 定义 Nacos Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithServerAddrs(addrs ...string) Option {
	return func(c *Config) { c.ServerAddrs = append([]string(nil), addrs...) }
}

func WithNamespaceID(ns string) Option {
	return func(c *Config) { c.NamespaceID = strings.TrimSpace(ns) }
}

func WithGroup(group string) Option {
	return func(c *Config) { c.Group = strings.TrimSpace(group) }
}

func WithDataID(dataID string) Option {
	return func(c *Config) { c.DataID = strings.TrimSpace(dataID) }
}

func WithFormat(format string) Option {
	return func(c *Config) { c.Format = strings.TrimSpace(format) }
}

func WithAuth(username, password string) Option {
	return func(c *Config) {
		c.Username = username
		c.Password = password
	}
}

func WithTimeout(d time.Duration) Option {
	return func(c *Config) { c.Timeout = config.Duration(d) }
}

func WithLogDir(dir string) Option {
	return func(c *Config) { c.LogDir = dir }
}

func WithCacheDir(dir string) Option {
	return func(c *Config) { c.CacheDir = dir }
}

func WithLogLevel(level string) Option {
	return func(c *Config) { c.LogLevel = strings.TrimSpace(level) }
}

func WithNotLoadCacheAtStart(v bool) Option {
	return func(c *Config) { c.NotLoadCacheAtStart = v }
}

type configClient interface {
	GetConfig(param vo.ConfigParam) (string, error)
	ListenConfig(params vo.ConfigParam) error
	CancelListenConfig(params vo.ConfigParam) error
	CloseClient()
}

type clientFactory func(cfg Config) (configClient, error)

// Starter 是 Nacos 配置中心连接器，同时实现 config.ConfigSource、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg     Config
	mem     *config.MemorySource
	factory clientFactory

	mu        sync.Mutex
	client    configClient
	started   bool
	listening bool
}

// New 通过三层配置覆盖创建 Nacos Starter 实例（内置默认值 < 外部配置源 < 代码级 Options）。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	cfg.Format = normalizeFormat(cfg.Format)

	return &Starter{
		cfg:     cfg,
		mem:     config.NewMemorySource(cfg.InstanceName, nil),
		factory: defaultClientFactory,
	}, nil
}

// Config 返回生效后的只读配置副本。
func (s *Starter) Config() Config {
	cp := s.cfg
	cp.ServerAddrs = append([]string(nil), s.cfg.ServerAddrs...)
	return cp
}

// Name 实现 tenon.Module 与 config.ConfigSource 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Decode 实现 config.ConfigSource 接口。
func (s *Starter) Decode(target any) error {
	return s.mem.Decode(target)
}

// Sub 实现 config.ConfigSource 接口，支持多实例隔离路径切分。
func (s *Starter) Sub(key string) config.ConfigSource {
	return s.mem.Sub(key)
}

// Watch 实现 config.ConfigSource 接口，监听 Nacos 热更新推送。
func (s *Starter) Watch(ctx context.Context, onChange func(config.ConfigSource)) (func(), error) {
	return s.mem.Watch(ctx, onChange)
}

// Init 执行配置校验。
func (s *Starter) Init(context.Context) error {
	return s.cfg.Validate()
}

// Start 连接 Nacos、拉取初始配置并开启长轮询热更新监听。
func (s *Starter) Start(context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("nacos: starter already started")
	}
	factory := s.factory
	s.mu.Unlock()

	client, err := factory(s.cfg)
	if err != nil {
		return fmt.Errorf("nacos: create client failed: %w", err)
	}

	raw, err := client.GetConfig(vo.ConfigParam{
		DataId: s.cfg.DataID,
		Group:  s.cfg.Group,
	})
	if err != nil {
		client.CloseClient()
		return fmt.Errorf("nacos: get initial config (data_id=%s, group=%s) failed: %w", s.cfg.DataID, s.cfg.Group, err)
	}

	parsed, err := parseContent(s.cfg.Format, raw)
	if err != nil {
		client.CloseClient()
		return fmt.Errorf("nacos: parse initial config failed: %w", err)
	}
	s.mem.Update(parsed)

	listenErr := client.ListenConfig(vo.ConfigParam{
		DataId: s.cfg.DataID,
		Group:  s.cfg.Group,
		OnChange: func(_, _, _, data string) {
			updated, parseErr := parseContent(s.cfg.Format, data)
			if parseErr == nil {
				s.mem.Update(updated)
			}
		},
	})
	if listenErr != nil {
		client.CloseClient()
		return fmt.Errorf("nacos: listen config failed: %w", listenErr)
	}

	s.mu.Lock()
	s.client = client
	s.started = true
	s.listening = true
	s.mu.Unlock()
	return nil
}

// Stop 幂等取消配置监听并关闭 Nacos 客户端。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	client := s.client
	listening := s.listening
	s.client = nil
	s.started = false
	s.listening = false
	s.mu.Unlock()

	if client == nil {
		return nil
	}
	var errs []error
	if listening {
		if err := client.CancelListenConfig(vo.ConfigParam{
			DataId: s.cfg.DataID,
			Group:  s.cfg.Group,
		}); err != nil {
			errs = append(errs, fmt.Errorf("nacos: cancel listen failed: %w", err))
		}
	}
	client.CloseClient()
	return errors.Join(errs...)
}

// HealthCheck 检查 Nacos 客户端连通性。
func (s *Starter) HealthCheck(context.Context) error {
	s.mu.Lock()
	client := s.client
	started := s.started
	s.mu.Unlock()

	if !started || client == nil {
		return errors.New("nacos: starter not started")
	}
	if _, err := client.GetConfig(vo.ConfigParam{
		DataId: s.cfg.DataID,
		Group:  s.cfg.Group,
	}); err != nil {
		return fmt.Errorf("nacos: health check failed: %w", err)
	}
	return nil
}

func defaultClientFactory(cfg Config) (configClient, error) {
	serverConfigs := make([]constant.ServerConfig, 0, len(cfg.ServerAddrs))
	for _, addr := range cfg.ServerAddrs {
		sc, err := parseServerConfig(addr)
		if err != nil {
			return nil, err
		}
		serverConfigs = append(serverConfigs, sc)
	}

	clientConfig := constant.NewClientConfig(
		constant.WithNamespaceId(cfg.NamespaceID),
		constant.WithTimeoutMs(uint64(cfg.Timeout.Std().Milliseconds())),
		constant.WithNotLoadCacheAtStart(cfg.NotLoadCacheAtStart),
		constant.WithLogDir(cfg.LogDir),
		constant.WithCacheDir(cfg.CacheDir),
		constant.WithLogLevel(cfg.LogLevel),
		constant.WithUsername(cfg.Username),
		constant.WithPassword(cfg.Password),
		constant.WithAccessKey(cfg.AccessKey),
		constant.WithSecretKey(cfg.SecretKey),
	)

	return clients.NewConfigClient(vo.NacosClientParam{
		ClientConfig:  clientConfig,
		ServerConfigs: serverConfigs,
	})
}

func parseServerConfig(raw string) (constant.ServerConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return constant.ServerConfig{}, errors.New("nacos: server addr cannot be empty")
	}

	scheme := "http"
	hostPort := trimmed
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return constant.ServerConfig{}, fmt.Errorf("nacos: invalid server addr %q: %w", raw, err)
		}
		if u.Scheme != "" {
			scheme = u.Scheme
		}
		hostPort = u.Host
	}

	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return constant.ServerConfig{}, fmt.Errorf("nacos: server addr %q must include host:port: %w", raw, err)
	}
	if strings.TrimSpace(host) == "" {
		return constant.ServerConfig{}, fmt.Errorf("nacos: server addr %q has empty host", raw)
	}
	port, err := strconv.ParseUint(portStr, 10, 64)
	if err != nil || port == 0 || port > 65535 {
		return constant.ServerConfig{}, fmt.Errorf("nacos: server addr %q has invalid port %q", raw, portStr)
	}

	return *constant.NewServerConfig(host, port, constant.WithScheme(scheme)), nil
}

func normalizeFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "yaml", "yml":
		return FormatYAML
	case "json":
		return FormatJSON
	default:
		return strings.ToLower(strings.TrimSpace(format))
	}
}

func parseContent(format, raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, nil
	}

	switch normalizeFormat(format) {
	case FormatJSON:
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, err
		}
		if out == nil {
			return map[string]any{}, nil
		}
		return out, nil
	case FormatYAML:
		var rawNode any
		if err := yaml.Unmarshal([]byte(raw), &rawNode); err != nil {
			return nil, err
		}
		if rawNode == nil {
			return map[string]any{}, nil
		}
		normalized := normalizeValue(rawNode)
		out, ok := normalized.(map[string]any)
		if !ok {
			return nil, errors.New("nacos: yaml root must be a mapping")
		}
		return out, nil
	default:
		return nil, fmt.Errorf("nacos: unsupported format %q", format)
	}
}

func normalizeValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		res := make(map[string]any, len(typed))
		for k, val := range typed {
			res[k] = normalizeValue(val)
		}
		return res
	case map[any]any:
		res := make(map[string]any, len(typed))
		for k, val := range typed {
			res[fmt.Sprint(k)] = normalizeValue(val)
		}
		return res
	case []any:
		res := make([]any, len(typed))
		for i, val := range typed {
			res[i] = normalizeValue(val)
		}
		return res
	default:
		return v
	}
}
