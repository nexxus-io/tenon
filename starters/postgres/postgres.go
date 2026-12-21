// Package postgres 提供 Tenon 的 PostgreSQL（pgx/v5 连接池）Starter，支持多实例隔离、健康检查与优雅停机。
package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nexxus-io/tenon/config"
)

// Config 定义 PostgreSQL Starter 的配置结构。
type Config struct {
	InstanceName       string        `json:"instance_name"`
	DSN                string        `json:"dsn"`
	Host               string        `json:"host"`
	Port               int           `json:"port"`
	User               string        `json:"user"`
	Password           string        `json:"password"`
	Database           string        `json:"database"`
	SSLMode            string        `json:"ssl_mode"`
	AllowEmptyPassword bool          `json:"allow_empty_password"`
	MaxConns           int32         `json:"max_conns"`
	MinConns           int32         `json:"min_conns"`
	MaxConnLifetime    config.Duration `json:"max_conn_lifetime"`
	MaxConnIdleTime    config.Duration `json:"max_conn_idle_time"`
	HealthCheckPeriod  config.Duration `json:"health_check_period"`
	ConnectTimeout     config.Duration `json:"connect_timeout"`
}

// DefaultConfig 返回 PostgreSQL Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:      "postgres",
		Port:              5432,
		SSLMode:           "disable",
		MaxConns:          20,
		MinConns:          2,
		MaxConnLifetime:   config.Duration(30 * time.Minute),
		MaxConnIdleTime:   config.Duration(5 * time.Minute),
		HealthCheckPeriod: config.Duration(30 * time.Second),
		ConnectTimeout:    config.Duration(5 * time.Second),
	}
}

// Validate 执行 Fail-Fast 校验：DSN 或 Host/User/Database/Password 缺失时启动即报错，绝不静默回退 127.0.0.1。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("postgres: instance_name cannot be empty")
	}
	if c.MaxConns <= 0 {
		return errors.New("postgres: max_conns must be positive")
	}
	if c.MinConns < 0 || c.MinConns > c.MaxConns {
		return errors.New("postgres: min_conns must be between 0 and max_conns")
	}
	if c.ConnectTimeout.Std() <= 0 {
		return errors.New("postgres: connect_timeout must be positive")
	}

	if strings.TrimSpace(c.DSN) != "" {
		parsed, err := pgxpool.ParseConfig(c.DSN)
		if err != nil {
			return fmt.Errorf("postgres: invalid dsn: %w", err)
		}
		if !dsnHasExplicitHost(c.DSN) || strings.TrimSpace(parsed.ConnConfig.Host) == "" {
			return errors.New("postgres: dsn must specify an explicit host")
		}
		if !c.AllowEmptyPassword && parsed.ConnConfig.Password == "" {
			return errors.New("postgres: password is required (set allow_empty_password=true to override)")
		}
		return nil
	}

	if strings.TrimSpace(c.Host) == "" {
		return errors.New("postgres: host or dsn is required")
	}
	if c.Port <= 0 || c.Port > 65535 {
		return errors.New("postgres: port must be between 1 and 65535")
	}
	if strings.TrimSpace(c.User) == "" {
		return errors.New("postgres: user is required")
	}
	if strings.TrimSpace(c.Database) == "" {
		return errors.New("postgres: database is required")
	}
	if !c.AllowEmptyPassword && c.Password == "" {
		return errors.New("postgres: password is required (set allow_empty_password=true to override)")
	}
	return nil
}

// BuildPoolConfig 根据配置构建 pgxpool.Config 并应用连接池参数。
func (c Config) BuildPoolConfig() (*pgxpool.Config, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}

	dsn := strings.TrimSpace(c.DSN)
	if dsn == "" {
		u := &url.URL{
			Scheme: "postgres",
			User:   url.UserPassword(c.User, c.Password),
			Host:   net.JoinHostPort(strings.TrimSpace(c.Host), strconv.Itoa(c.Port)),
			Path:   "/" + strings.TrimSpace(c.Database),
		}
		q := url.Values{}
		if sslMode := strings.TrimSpace(c.SSLMode); sslMode != "" {
			q.Set("sslmode", sslMode)
		}
		u.RawQuery = q.Encode()
		dsn = u.String()
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse pool config failed: %w", err)
	}
	poolCfg.MaxConns = c.MaxConns
	poolCfg.MinConns = c.MinConns
	if c.MaxConnLifetime.Std() > 0 {
		poolCfg.MaxConnLifetime = c.MaxConnLifetime.Std()
	}
	if c.MaxConnIdleTime.Std() > 0 {
		poolCfg.MaxConnIdleTime = c.MaxConnIdleTime.Std()
	}
	if c.HealthCheckPeriod.Std() > 0 {
		poolCfg.HealthCheckPeriod = c.HealthCheckPeriod.Std()
	}
	poolCfg.ConnConfig.ConnectTimeout = c.ConnectTimeout.Std()
	return poolCfg, nil
}

// Option 定义 PostgreSQL Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithDSN(dsn string) Option {
	return func(c *Config) { c.DSN = strings.TrimSpace(dsn) }
}

func WithHost(host string, port int) Option {
	return func(c *Config) {
		c.Host = strings.TrimSpace(host)
		if port > 0 {
			c.Port = port
		}
	}
}

func WithCredentials(user, password, database string) Option {
	return func(c *Config) {
		c.User = strings.TrimSpace(user)
		c.Password = password
		c.Database = strings.TrimSpace(database)
	}
}

func WithSSLMode(mode string) Option {
	return func(c *Config) { c.SSLMode = strings.TrimSpace(mode) }
}

func WithAllowEmptyPassword(allow bool) Option {
	return func(c *Config) { c.AllowEmptyPassword = allow }
}

func WithPoolSize(minConns, maxConns int32) Option {
	return func(c *Config) {
		c.MinConns = minConns
		c.MaxConns = maxConns
	}
}

func WithConnectTimeout(d time.Duration) Option {
	return func(c *Config) { c.ConnectTimeout = config.Duration(d) }
}

type poolHandle interface {
	Ping(ctx context.Context) error
	Close()
}

type poolFactory func(ctx context.Context, cfg *pgxpool.Config) (poolHandle, *pgxpool.Pool, error)

// Starter 是 PostgreSQL 连接池托管模块，实现 tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg     Config
	factory poolFactory

	mu      sync.Mutex
	handle  poolHandle
	rawPool *pgxpool.Pool
	started bool
}

// New 通过三层配置覆盖创建 PostgreSQL Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	return &Starter{
		cfg:     cfg,
		factory: defaultPoolFactory,
	}, nil
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	return s.cfg
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Pool 返回底层 *pgxpool.Pool（仅在 Start 成功后非 nil）。
func (s *Starter) Pool() *pgxpool.Pool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rawPool
}

// Init 校验配置与 DSN 合法性。
func (s *Starter) Init(context.Context) error {
	_, err := s.cfg.BuildPoolConfig()
	return err
}

// Start 建立连接池并执行连通性 Ping 校验，失败时立即清理连接池并报错。
func (s *Starter) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("postgres: starter already started")
	}
	factory := s.factory
	s.mu.Unlock()

	poolCfg, err := s.cfg.BuildPoolConfig()
	if err != nil {
		return err
	}

	connCtx, cancel := context.WithTimeout(ctx, s.cfg.ConnectTimeout.Std())
	defer cancel()

	handle, rawPool, err := factory(connCtx, poolCfg)
	if err != nil {
		return fmt.Errorf("postgres: connect failed: %w", err)
	}
	if err := handle.Ping(connCtx); err != nil {
		handle.Close()
		return fmt.Errorf("postgres: initial ping failed: %w", err)
	}

	s.mu.Lock()
	s.handle = handle
	s.rawPool = rawPool
	s.started = true
	s.mu.Unlock()
	return nil
}

// Stop 幂等关闭 PostgreSQL 连接池。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	handle := s.handle
	s.handle = nil
	s.rawPool = nil
	s.started = false
	s.mu.Unlock()

	if handle != nil {
		handle.Close()
	}
	return nil
}

// HealthCheck 执行 PostgreSQL 连通性探测。
func (s *Starter) HealthCheck(ctx context.Context) error {
	s.mu.Lock()
	handle := s.handle
	started := s.started
	s.mu.Unlock()

	if !started || handle == nil {
		return errors.New("postgres: starter not started")
	}
	if err := handle.Ping(ctx); err != nil {
		return fmt.Errorf("postgres: health check failed: %w", err)
	}
	return nil
}

func defaultPoolFactory(ctx context.Context, cfg *pgxpool.Config) (poolHandle, *pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return pool, pool, nil
}

func dsnHasExplicitHost(dsn string) bool {
	trimmed := strings.TrimSpace(dsn)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		u, err := url.Parse(trimmed)
		return err == nil && strings.TrimSpace(u.Hostname()) != ""
	}
	for _, field := range strings.Fields(trimmed) {
		if strings.HasPrefix(field, "host=") && len(field) > len("host=") {
			return true
		}
	}
	return false
}
