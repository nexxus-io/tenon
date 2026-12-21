// Package valkey 提供 Tenon 的 Valkey（valkey-go）Starter，支持多实例 DB 隔离、密码 Fail-Fast 校验、健康检查与优雅停机。
package valkey

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	vk "github.com/valkey-io/valkey-go"

	"github.com/nexxus-io/tenon/config"
)

// Config 定义 Valkey Starter 的配置结构。
type Config struct {
	InstanceName       string        `json:"instance_name"`
	Addrs              []string      `json:"addrs"`
	Username           string        `json:"username"`
	Password           string        `json:"password"`
	AllowEmptyPassword bool          `json:"allow_empty_password"`
	DB                 int           `json:"db"`
	DialTimeout        config.Duration `json:"dial_timeout"`
	ConnWriteTimeout   config.Duration `json:"conn_write_timeout"`
	DisableCache       bool          `json:"disable_cache"`
	ClientName         string        `json:"client_name"`
}

// DefaultConfig 返回 Valkey Starter 内置默认配置。
// 默认关闭客户端缓存（DisableCache: true）以保证鉴权/会话场景的强一致性。
func DefaultConfig() Config {
	return Config{
		InstanceName:     "valkey",
		DB:               0,
		DialTimeout:      config.Duration(5 * time.Second),
		ConnWriteTimeout: config.Duration(5 * time.Second),
		DisableCache:     true,
	}
}

// Validate 执行 Fail-Fast 校验：Addrs 与 Password 默认必填，绝不静默回退 127.0.0.1。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("valkey: instance_name cannot be empty")
	}
	if len(c.Addrs) == 0 {
		return errors.New("valkey: addrs is required")
	}
	for _, addr := range c.Addrs {
		if strings.TrimSpace(addr) == "" {
			return errors.New("valkey: addr item cannot be empty")
		}
	}
	if !c.AllowEmptyPassword && c.Password == "" {
		return errors.New("valkey: password is required (set allow_empty_password=true to override)")
	}
	if c.DB < 0 {
		return errors.New("valkey: db cannot be negative")
	}
	if c.DialTimeout.Std() <= 0 {
		return errors.New("valkey: dial_timeout must be positive")
	}
	if c.ConnWriteTimeout.Std() <= 0 {
		return errors.New("valkey: conn_write_timeout must be positive")
	}
	return nil
}

// BuildClientOption 将配置转换为 valkey-go 的 ClientOption。
func (c Config) BuildClientOption() vk.ClientOption {
	addrs := make([]string, len(c.Addrs))
	for i, a := range c.Addrs {
		addrs[i] = strings.TrimSpace(a)
	}
	return vk.ClientOption{
		InitAddress:      addrs,
		Username:         c.Username,
		Password:         c.Password,
		SelectDB:         c.DB,
		DisableCache:     c.DisableCache,
		ConnWriteTimeout: c.ConnWriteTimeout.Std(),
		ClientName:       c.ClientName,
		Dialer: net.Dialer{
			Timeout: c.DialTimeout.Std(),
		},
	}
}

// Option 定义 Valkey Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithAddrs(addrs ...string) Option {
	return func(c *Config) { c.Addrs = append([]string(nil), addrs...) }
}

func WithAuth(username, password string) Option {
	return func(c *Config) {
		c.Username = username
		c.Password = password
	}
}

func WithPassword(password string) Option {
	return func(c *Config) { c.Password = password }
}

func WithAllowEmptyPassword(allow bool) Option {
	return func(c *Config) { c.AllowEmptyPassword = allow }
}

func WithDB(db int) Option {
	return func(c *Config) { c.DB = db }
}

func WithDialTimeout(d time.Duration) Option {
	return func(c *Config) { c.DialTimeout = config.Duration(d) }
}

func WithConnWriteTimeout(d time.Duration) Option {
	return func(c *Config) { c.ConnWriteTimeout = config.Duration(d) }
}

func WithDisableCache(disable bool) Option {
	return func(c *Config) { c.DisableCache = disable }
}

func WithClientName(name string) Option {
	return func(c *Config) { c.ClientName = strings.TrimSpace(name) }
}

type clientHandle interface {
	Ping(ctx context.Context) error
	Close()
}

type realClientHandle struct {
	client vk.Client
}

func (h realClientHandle) Ping(ctx context.Context) error {
	return h.client.Do(ctx, h.client.B().Ping().Build()).Error()
}

func (h realClientHandle) Close() {
	h.client.Close()
}

type clientFactory func(opt vk.ClientOption) (clientHandle, vk.Client, error)

// Starter 是 Valkey 客户端托管模块，实现 tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg     Config
	factory clientFactory

	mu      sync.Mutex
	handle  clientHandle
	raw     vk.Client
	started bool
}

// New 通过三层配置覆盖创建 Valkey Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	return &Starter{
		cfg:     cfg,
		factory: defaultClientFactory,
	}, nil
}

// Config 返回生效后的只读配置副本。
func (s *Starter) Config() Config {
	cp := s.cfg
	cp.Addrs = append([]string(nil), s.cfg.Addrs...)
	return cp
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Client 返回底层 valkey.Client（仅在 Start 成功后非 nil）。
func (s *Starter) Client() vk.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw
}

// Init 执行配置校验。
func (s *Starter) Init(context.Context) error {
	return s.cfg.Validate()
}

// Start 建立 Valkey 连接并执行 PING 连通性校验，失败时立即关闭连接并报错。
func (s *Starter) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("valkey: starter already started")
	}
	factory := s.factory
	s.mu.Unlock()

	opt := s.cfg.BuildClientOption()
	handle, raw, err := factory(opt)
	if err != nil {
		return fmt.Errorf("valkey: create client failed: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, s.cfg.DialTimeout.Std())
	defer cancel()
	if err := handle.Ping(pingCtx); err != nil {
		handle.Close()
		return fmt.Errorf("valkey: initial ping failed: %w", err)
	}

	s.mu.Lock()
	s.handle = handle
	s.raw = raw
	s.started = true
	s.mu.Unlock()
	return nil
}

// Stop 幂等关闭 Valkey 客户端。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	handle := s.handle
	s.handle = nil
	s.raw = nil
	s.started = false
	s.mu.Unlock()

	if handle != nil {
		handle.Close()
	}
	return nil
}

// HealthCheck 执行 Valkey PING 探测。
func (s *Starter) HealthCheck(ctx context.Context) error {
	s.mu.Lock()
	handle := s.handle
	started := s.started
	s.mu.Unlock()

	if !started || handle == nil {
		return errors.New("valkey: starter not started")
	}
	if err := handle.Ping(ctx); err != nil {
		return fmt.Errorf("valkey: health check failed: %w", err)
	}
	return nil
}

func defaultClientFactory(opt vk.ClientOption) (clientHandle, vk.Client, error) {
	client, err := vk.NewClient(opt)
	if err != nil {
		return nil, nil, err
	}
	return realClientHandle{client: client}, client, nil
}
