package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/errx"
)

// Middleware 定义标准 HTTP 中间件函数。
type Middleware func(http.Handler) http.Handler

// Router 定义基于标准库 net/http（Go 1.22+ ServeMux 语法）的路由抽象。
type Router interface {
	Handle(pattern string, h http.Handler)
	HandleFunc(pattern string, fn http.HandlerFunc)
	Use(mws ...Middleware)
	Group(prefix string, mws ...Middleware) Router
}

// Server 定义受 Tenon 托管的 HTTP 服务 SPI。
type Server interface {
	tenon.Module
	Router() Router
	Addr() string
	Handler() http.Handler
}

// Option 定义 StdServer 的代码级配置选项。
type Option func(*StdServer)

// WithName 设置 HTTP 模块名称。
func WithName(name string) Option {
	return func(s *StdServer) {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			s.name = trimmed
		}
	}
}

// WithAddr 设置监听地址（如 ":8080" 或 "127.0.0.1:0"）。
func WithAddr(addr string) Option {
	return func(s *StdServer) {
		if trimmed := strings.TrimSpace(addr); trimmed != "" {
			s.addr = trimmed
		}
	}
}

// WithReadHeaderTimeout 设置读取请求头超时时间。
func WithReadHeaderTimeout(d time.Duration) Option {
	return func(s *StdServer) {
		if d > 0 {
			s.readHeaderTimeout = d
		}
	}
}

// WithReadTimeout 设置读取完整请求超时时间。
func WithReadTimeout(d time.Duration) Option {
	return func(s *StdServer) {
		if d > 0 {
			s.readTimeout = d
		}
	}
}

// WithWriteTimeout 设置写响应超时时间。
func WithWriteTimeout(d time.Duration) Option {
	return func(s *StdServer) {
		if d > 0 {
			s.writeTimeout = d
		}
	}
}

// WithIdleTimeout 设置 Keep-Alive 空闲连接超时时间。
func WithIdleTimeout(d time.Duration) Option {
	return func(s *StdServer) {
		if d > 0 {
			s.idleTimeout = d
		}
	}
}

// WithMiddleware 追加服务器级全局中间件（包裹在 ServeMux 最外层，覆盖 OPTIONS 预检与 404/405 响应）。
func WithMiddleware(mws ...Middleware) Option {
	return func(s *StdServer) {
		for _, mw := range mws {
			if mw != nil {
				s.globalMiddlewares = append(s.globalMiddlewares, mw)
			}
		}
	}
}

// WithListener 指定自定义 net.Listener（如 TLS Listener、Unix Socket 或测试用内存 Listener）。
func WithListener(ln net.Listener) Option {
	return func(s *StdServer) {
		if ln != nil {
			s.customListener = ln
		}
	}
}

// StdServer 是基于标准库 net/http.Server 与 http.ServeMux 的最小默认实现。
type StdServer struct {
	name              string
	addr              string
	readHeaderTimeout time.Duration
	readTimeout       time.Duration
	writeTimeout      time.Duration
	idleTimeout       time.Duration
	customListener    net.Listener

	mux               *http.ServeMux
	router            *muxRouter
	globalMiddlewares []Middleware

	mu         sync.Mutex
	listener   net.Listener
	httpServer *http.Server
	serveErrCh chan error
}

// New 创建基于标准库 net/http 的 HTTP 服务实例。
func New(opts ...Option) *StdServer {
	mux := http.NewServeMux()
	s := &StdServer{
		name:              "httpserver",
		addr:              ":8080",
		readHeaderTimeout: 5 * time.Second,
		readTimeout:       30 * time.Second,
		writeTimeout:      30 * time.Second,
		idleTimeout:       60 * time.Second,
		mux:               mux,
		router: &muxRouter{
			mux: mux,
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Name 实现 tenon.Module 接口。
func (s *StdServer) Name() string {
	return s.name
}

// Router 返回根路由器。
func (s *StdServer) Router() Router {
	return s.router
}

// Addr 返回当前监听地址（启动后返回实际绑定地址，支持 :0 随机端口）。
func (s *StdServer) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.addr
}

// Handler 返回包裹了服务器级全局中间件的完整 http.Handler（可直接用于 httptest）。
func (s *StdServer) Handler() http.Handler {
	return chainMiddlewares(s.mux, s.globalMiddlewares)
}

// Init 校验基础监听参数。
func (s *StdServer) Init(context.Context) error {
	if strings.TrimSpace(s.addr) == "" {
		return errors.New("httpserver: addr cannot be empty")
	}
	return nil
}

// Start 同步绑定端口并在后台启动 HTTP 服务（端口占用时立即 Fail-Fast 报错）。
func (s *StdServer) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.httpServer != nil {
		return errors.New("httpserver: server already started")
	}

	var ln net.Listener
	if s.customListener != nil {
		ln = s.customListener
	} else {
		lc := net.ListenConfig{}
		var err error
		ln, err = lc.Listen(ctx, "tcp", s.addr)
		if err != nil {
			return fmt.Errorf("httpserver: listen %q failed: %w", s.addr, err)
		}
	}

	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           s.Handler(),
		ReadHeaderTimeout: s.readHeaderTimeout,
		ReadTimeout:       s.readTimeout,
		WriteTimeout:      s.writeTimeout,
		IdleTimeout:       s.idleTimeout,
	}

	errCh := make(chan error, 1)
	s.listener = ln
	s.httpServer = srv
	s.serveErrCh = errCh

	go func() {
		defer close(errCh)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()

	return nil
}

// Stop 执行 HTTP 服务优雅停机。
func (s *StdServer) Stop(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpServer
	errCh := s.serveErrCh
	s.httpServer = nil
	s.listener = nil
	s.serveErrCh = nil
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

type muxRouter struct {
	mux         *http.ServeMux
	prefix      string
	middlewares []Middleware
}

func (r *muxRouter) Use(mws ...Middleware) {
	for _, mw := range mws {
		if mw != nil {
			r.middlewares = append(r.middlewares, mw)
		}
	}
}

func (r *muxRouter) Group(prefix string, mws ...Middleware) Router {
	combined := make([]Middleware, 0, len(r.middlewares)+len(mws))
	combined = append(combined, r.middlewares...)
	for _, mw := range mws {
		if mw != nil {
			combined = append(combined, mw)
		}
	}
	return &muxRouter{
		mux:         r.mux,
		prefix:      joinPath(r.prefix, prefix),
		middlewares: combined,
	}
}

func (r *muxRouter) Handle(pattern string, h http.Handler) {
	fullPattern := joinPattern(r.prefix, pattern)
	wrapped := chainMiddlewares(h, r.middlewares)
	r.mux.Handle(fullPattern, wrapped)
}

func (r *muxRouter) HandleFunc(pattern string, fn http.HandlerFunc) {
	r.Handle(pattern, fn)
}

func chainMiddlewares(h http.Handler, mws []Middleware) http.Handler {
	wrapped := h
	for i := len(mws) - 1; i >= 0; i-- {
		wrapped = mws[i](wrapped)
	}
	return wrapped
}

// joinPattern 将分组前缀与 Go 1.22+ ServeMux 模式（如 "GET /users/{id}" 或 "/ping"）正确拼接。
func joinPattern(prefix, pattern string) string {
	trimmed := strings.TrimSpace(pattern)
	if prefix == "" {
		return trimmed
	}

	method := ""
	pathPart := trimmed
	if idx := strings.IndexByte(trimmed, ' '); idx > 0 {
		method = strings.TrimSpace(trimmed[:idx])
		pathPart = strings.TrimSpace(trimmed[idx+1:])
	}

	fullPath := joinPath(prefix, pathPart)
	if method != "" {
		return method + " " + fullPath
	}
	return fullPath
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

// WriteJSON 输出标准 JSON 响应。
func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if data == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(data)
}

// WriteError 将 error（优先识别 *errx.Error）输出为标准 JSON 错误响应。
func WriteError(w http.ResponseWriter, err error) {
	if err == nil {
		WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}
	if appErr, ok := errx.FromError(err); ok {
		WriteJSON(w, errx.HTTPStatus(appErr), appErr)
		return
	}
	WriteJSON(w, http.StatusInternalServerError, errx.Internal("INTERNAL_ERROR", "服务器内部错误"))
}

// HealthHandler 返回标准健康检查 HTTP 处理函数：健康返回 200，异常返回 503。
func HealthHandler(checker func(context.Context) tenon.HealthReport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		report := checker(r.Context())
		status := http.StatusOK
		if report.Status != tenon.HealthStatusUp {
			status = http.StatusServiceUnavailable
		}
		WriteJSON(w, status, report)
	}
}
