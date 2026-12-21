// Package ginserver 提供 Tenon 的可选 Gin HTTP 服务 Starter，
// 实现 httpserver.Server、httpserver.Router、tenon.Module 与 HealthChecker，
// 支持与原生 Gin 路由和 Tenon 通用业务域模块（net/http Go 1.22+ 路由语法）零侵入共存。
package ginserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

// MetricsObserver 定义与 starters/prometheus 解耦的路由级指标观测接口。
// starters/prometheus.Starter 天然实现该接口，上层可直接通过 WithMetricsObserver(promStarter) 零胶水接入。
type MetricsObserver interface {
	OnInFlightChange(delta float64)
	ObserveRequest(method, route string, status int, duration time.Duration)
}

// Config 定义 Gin Server Starter 的配置结构。
type Config struct {
	InstanceName      string          `json:"instance_name"`
	Addr              string          `json:"addr"`
	Mode              string          `json:"mode"`
	ReadHeaderTimeout config.Duration `json:"read_header_timeout"`
	ReadTimeout       config.Duration `json:"read_timeout"`
	WriteTimeout      config.Duration `json:"write_timeout"`
	IdleTimeout       config.Duration `json:"idle_timeout"`
}

// DefaultConfig 返回 Gin Server 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:      "ginserver",
		Addr:              ":8080",
		Mode:              gin.ReleaseMode,
		ReadHeaderTimeout: config.Duration(5 * time.Second),
		ReadTimeout:       config.Duration(30 * time.Second),
		WriteTimeout:      config.Duration(30 * time.Second),
		IdleTimeout:       config.Duration(60 * time.Second),
	}
}

// Validate 执行 Fail-Fast 校验。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("ginserver: instance_name cannot be empty")
	}
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("ginserver: addr cannot be empty")
	}
	switch strings.TrimSpace(c.Mode) {
	case "", gin.ReleaseMode, gin.DebugMode, gin.TestMode:
	default:
		return fmt.Errorf("ginserver: unsupported gin mode %q", c.Mode)
	}
	return nil
}

// RuntimeOptions 定义代码级非序列化扩展项（日志、CORS、指标观测器、自定义 Listener 等）。
type RuntimeOptions struct {
	Logger          *slog.Logger
	CORS            *httpserver.CORSConfig
	MetricsObserver MetricsObserver
	Listener        net.Listener
	RequestIDOpts   []httpserver.RequestIDOption
}

// Option 定义 Gin Server Starter 的代码级配置选项。
type Option func(*Config, *RuntimeOptions)

func WithInstanceName(name string) Option {
	return func(c *Config, _ *RuntimeOptions) { c.InstanceName = strings.TrimSpace(name) }
}

func WithAddr(addr string) Option {
	return func(c *Config, _ *RuntimeOptions) { c.Addr = strings.TrimSpace(addr) }
}

func WithMode(mode string) Option {
	return func(c *Config, _ *RuntimeOptions) { c.Mode = strings.TrimSpace(mode) }
}

func WithTimeouts(readHeader, read, write, idle time.Duration) Option {
	return func(c *Config, _ *RuntimeOptions) {
		if readHeader > 0 {
			c.ReadHeaderTimeout = config.Duration(readHeader)
		}
		if read > 0 {
			c.ReadTimeout = config.Duration(read)
		}
		if write > 0 {
			c.WriteTimeout = config.Duration(write)
		}
		if idle > 0 {
			c.IdleTimeout = config.Duration(idle)
		}
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(_ *Config, r *RuntimeOptions) { r.Logger = logger }
}

func WithCORS(cfg httpserver.CORSConfig) Option {
	return func(_ *Config, r *RuntimeOptions) {
		cp := cfg
		r.CORS = &cp
	}
}

func WithMetricsObserver(obs MetricsObserver) Option {
	return func(_ *Config, r *RuntimeOptions) { r.MetricsObserver = obs }
}

func WithListener(ln net.Listener) Option {
	return func(_ *Config, r *RuntimeOptions) { r.Listener = ln }
}

func WithRequestIDOptions(opts ...httpserver.RequestIDOption) Option {
	return func(_ *Config, r *RuntimeOptions) { r.RequestIDOpts = append(r.RequestIDOpts, opts...) }
}

// Starter 是基于 Gin 的 HTTP 服务连接器，实现 httpserver.Server、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg            Config
	customListener net.Listener
	engine         *gin.Engine
	router         *ginRouter

	mu         sync.Mutex
	listener   net.Listener
	httpServer *http.Server
	serveErrCh chan error
	started    bool
}

// New 通过三层配置覆盖创建 Gin Server Starter 实例。
// 默认内置中间件链顺序：RequestID -> Prometheus(MetricsObserver) -> Recovery -> AccessLog -> CORS。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	rtOpts := RuntimeOptions{Logger: slog.Default()}
	cfgOpts := make([]config.Option[Config], 0, len(opts))
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		o := opt
		cfgOpts = append(cfgOpts, func(c *Config) { o(c, &rtOpts) })
	}

	cfg, err := config.Bind(DefaultConfig(), src, cfgOpts...)
	if err != nil {
		return nil, err
	}
	if cfg.Mode == "" {
		cfg.Mode = gin.ReleaseMode
	}
	if rtOpts.Logger == nil {
		rtOpts.Logger = slog.Default()
	}

	gin.SetMode(cfg.Mode)
	engine := gin.New()
	engine.HandleMethodNotAllowed = true

	// 统一 NoRoute / NoMethod 输出 errx 风格 JSON 响应
	engine.NoRoute(func(c *gin.Context) {
		httpserver.WriteError(c.Writer, errx.NotFound("HTTP_NOT_FOUND", "接口不存在"))
	})
	engine.NoMethod(func(c *gin.Context) {
		httpserver.WriteError(c.Writer, errx.New("HTTP_METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, "请求方法不支持"))
	})

	// 默认中间件链：RequestID -> Prometheus -> Recovery -> AccessLog -> CORS
	engine.Use(WrapMiddleware(httpserver.RequestID(rtOpts.RequestIDOpts...)))
	if rtOpts.MetricsObserver != nil {
		engine.Use(metricsMiddleware(rtOpts.MetricsObserver))
	}
	engine.Use(WrapMiddleware(httpserver.Recovery(rtOpts.Logger)))
	engine.Use(WrapMiddleware(httpserver.AccessLog(rtOpts.Logger)))
	if rtOpts.CORS != nil {
		engine.Use(WrapMiddleware(httpserver.CORS(*rtOpts.CORS)))
	}

	return &Starter{
		cfg:            cfg,
		customListener: rtOpts.Listener,
		engine:         engine,
		router: &ginRouter{
			engine: engine,
		},
	}, nil
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config { return s.cfg }

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string { return s.cfg.InstanceName }

// Engine 返回底层 *gin.Engine，供原生 Gin 业务路由直接使用。
func (s *Starter) Engine() *gin.Engine { return s.engine }

// Group 创建原生 Gin 路由分组。
func (s *Starter) Group(prefix string, handlers ...gin.HandlerFunc) *gin.RouterGroup {
	return s.engine.Group(prefix, handlers...)
}

// Router 返回实现 httpserver.Router 的适配器，供 Tenon 通用模块（identity/authorization 等）零侵入挂载。
func (s *Starter) Router() httpserver.Router { return s.router }

// Handler 返回完整 http.Handler（即 *gin.Engine），可直接用于 httptest。
func (s *Starter) Handler() http.Handler { return s.engine }

// Addr 返回当前监听地址（启动后返回实际绑定地址，支持 :0 随机端口）。
func (s *Starter) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.cfg.Addr
}

// Init 校验配置合法性。
func (s *Starter) Init(context.Context) error { return s.cfg.Validate() }

// Start 同步绑定端口（Fail-Fast）并在后台启动 Gin HTTP 服务。
func (s *Starter) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		return errors.New("ginserver: starter already started")
	}

	var ln net.Listener
	if s.customListener != nil {
		ln = s.customListener
	} else {
		lc := net.ListenConfig{}
		var err error
		ln, err = lc.Listen(ctx, "tcp", s.cfg.Addr)
		if err != nil {
			return fmt.Errorf("ginserver: listen %q failed: %w", s.cfg.Addr, err)
		}
	}

	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           s.engine,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout.Std(),
		ReadTimeout:       s.cfg.ReadTimeout.Std(),
		WriteTimeout:      s.cfg.WriteTimeout.Std(),
		IdleTimeout:       s.cfg.IdleTimeout.Std(),
	}

	errCh := make(chan error, 1)
	s.listener = ln
	s.httpServer = srv
	s.serveErrCh = errCh
	s.started = true

	go func() {
		defer close(errCh)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()
	return nil
}

// Stop 幂等执行优雅停机。
func (s *Starter) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	srv := s.httpServer
	errCh := s.serveErrCh
	s.httpServer = nil
	s.listener = nil
	s.serveErrCh = nil
	s.started = false
	s.mu.Unlock()

	if srv == nil {
		return nil
	}
	shutdownErr := srv.Shutdown(ctx)
	var serveErr error
	if errCh != nil {
		serveErr = <-errCh
	}
	return errors.Join(shutdownErr, serveErr)
}

// HealthCheck 实现 tenon.HealthChecker 接口。
func (s *Starter) HealthCheck(context.Context) error {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		return errors.New("ginserver: starter not started")
	}
	return nil
}

// WrapMiddleware 将标准 Tenon httpserver.Middleware 无缝适配为 Gin 中间件。
// 若中间件修改了 r.Context()（例如 identity.RequireAuth 注入 Principal 或 RequestID），
// 会自动同步回 c.Request；若中间件直接拦截响应（例如 401/403），则中止后续 Gin Handler 链。
func WrapMiddleware(mw httpserver.Middleware) gin.HandlerFunc {
	if mw == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return func(c *gin.Context) {
		nextCalled := false
		nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nextCalled = true
			c.Request = r
			if rw, ok := w.(gin.ResponseWriter); ok {
				c.Writer = rw
			} else {
				c.Writer = &wrappedResponseWriter{ResponseWriter: c.Writer, raw: w}
			}
			c.Next()
		})
		mw(nextHandler).ServeHTTP(c.Writer, c.Request)
		if !nextCalled {
			c.Abort()
		}
	}
}

type wrappedResponseWriter struct {
	gin.ResponseWriter
	raw http.ResponseWriter
}

func (w *wrappedResponseWriter) Header() http.Header { return w.raw.Header() }
func (w *wrappedResponseWriter) WriteHeader(code int) {
	w.raw.WriteHeader(code)
}
func (w *wrappedResponseWriter) Write(p []byte) (int, error) {
	return w.raw.Write(p)
}
func (w *wrappedResponseWriter) WriteString(s string) (int, error) {
	return w.raw.Write([]byte(s))
}

func metricsMiddleware(obs MetricsObserver) gin.HandlerFunc {
	return func(c *gin.Context) {
		obs.OnInFlightChange(1)
		defer obs.OnInFlightChange(-1)

		start := time.Now()
		c.Next()

		route := strings.TrimSpace(c.FullPath())
		if route == "" {
			route = "unmatched"
		}
		obs.ObserveRequest(c.Request.Method, route, c.Writer.Status(), time.Since(start))
	}
}

type ginRouter struct {
	engine      *gin.Engine
	prefix      string
	middlewares []httpserver.Middleware
}

func (r *ginRouter) Use(mws ...httpserver.Middleware) {
	for _, mw := range mws {
		if mw != nil {
			r.middlewares = append(r.middlewares, mw)
		}
	}
}

func (r *ginRouter) Group(prefix string, mws ...httpserver.Middleware) httpserver.Router {
	combined := make([]httpserver.Middleware, 0, len(r.middlewares)+len(mws))
	combined = append(combined, r.middlewares...)
	for _, mw := range mws {
		if mw != nil {
			combined = append(combined, mw)
		}
	}
	return &ginRouter{
		engine:      r.engine,
		prefix:      joinPath(r.prefix, prefix),
		middlewares: combined,
	}
}

func (r *ginRouter) HandleFunc(pattern string, fn http.HandlerFunc) {
	r.Handle(pattern, fn)
}

func (r *ginRouter) Handle(pattern string, h http.Handler) {
	method, ginPath := convertPattern(r.prefix, pattern)
	wrapped := chainHTTPMiddlewares(h, r.middlewares)

	handler := func(c *gin.Context) {
		req := c.Request
		for _, p := range c.Params {
			req.SetPathValue(p.Key, p.Value)
		}
		wrapped.ServeHTTP(c.Writer, req)
	}

	if method == "" {
		r.engine.Any(ginPath, handler)
		return
	}
	r.engine.Handle(method, ginPath, handler)
}

func chainHTTPMiddlewares(h http.Handler, mws []httpserver.Middleware) http.Handler {
	wrapped := h
	for i := len(mws) - 1; i >= 0; i-- {
		wrapped = mws[i](wrapped)
	}
	return wrapped
}

// convertPattern 将 Go 1.22+ ServeMux 模式（如 "GET /api/v1/roles/{id}"、"/files/{path...}"）
// 转换为 Gin 的 HTTP Method 与路径格式（":id"、"*path"）。
func convertPattern(prefix, pattern string) (string, string) {
	trimmed := strings.TrimSpace(pattern)
	method := ""
	pathPart := trimmed
	if idx := strings.IndexByte(trimmed, ' '); idx > 0 {
		method = strings.ToUpper(strings.TrimSpace(trimmed[:idx]))
		pathPart = strings.TrimSpace(trimmed[idx+1:])
	}

	fullPath := joinPath(prefix, pathPart)
	return method, convertGo122PathToGin(fullPath)
}

func convertGo122PathToGin(path string) string {
	if !strings.Contains(path, "{") {
		return path
	}
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && len(seg) > 2 {
			inner := seg[1 : len(seg)-1]
			if strings.HasSuffix(inner, "...") {
				segments[i] = "*" + strings.TrimSuffix(inner, "...")
			} else if inner == "$" {
				segments[i] = ""
			} else {
				segments[i] = ":" + inner
			}
		}
	}
	res := strings.Join(segments, "/")
	if !strings.HasPrefix(res, "/") {
		res = "/" + res
	}
	return res
}

func joinPath(prefix, path string) string {
	p := strings.TrimRight(strings.TrimSpace(prefix), "/")
	if p != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	s := strings.TrimSpace(path)
	if s == "" {
		if p == "" {
			return "/"
		}
		return p
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	if p == "" {
		return s
	}
	if s == "/" {
		return p + "/"
	}
	return p + s
}
