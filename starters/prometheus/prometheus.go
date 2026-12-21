// Package prometheus 提供 Tenon 的 Prometheus 指标采集 Starter（多实例独立 Registry + /metrics Handler + HTTP 中间件）。
package prometheus

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/httpserver"
)

// Config 定义 Prometheus Starter 的配置结构。
type Config struct {
	InstanceName           string    `json:"instance_name"`
	Namespace              string    `json:"namespace"`
	Subsystem              string    `json:"subsystem"`
	Path                   string    `json:"path"`
	EnableGoCollector      bool      `json:"enable_go_collector"`
	EnableProcessCollector bool      `json:"enable_process_collector"`
	DurationBuckets        []float64 `json:"duration_buckets"`
}

// DefaultConfig 返回 Prometheus Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:           "prometheus",
		Namespace:              "tenon",
		Path:                   "/metrics",
		EnableGoCollector:      true,
		EnableProcessCollector: true,
		DurationBuckets:        prom.DefBuckets,
	}
}

// Validate 执行 Fail-Fast 校验。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("prometheus: instance_name cannot be empty")
	}
	if strings.TrimSpace(c.Path) == "" || !strings.HasPrefix(strings.TrimSpace(c.Path), "/") {
		return errors.New("prometheus: path must start with '/'")
	}
	return nil
}

// Option 定义 Prometheus Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithNamespace(ns string) Option {
	return func(c *Config) { c.Namespace = strings.TrimSpace(ns) }
}

func WithSubsystem(sub string) Option {
	return func(c *Config) { c.Subsystem = strings.TrimSpace(sub) }
}

func WithPath(path string) Option {
	return func(c *Config) { c.Path = strings.TrimSpace(path) }
}

func WithCollectors(enableGo, enableProcess bool) Option {
	return func(c *Config) {
		c.EnableGoCollector = enableGo
		c.EnableProcessCollector = enableProcess
	}
}

func WithDurationBuckets(buckets ...float64) Option {
	return func(c *Config) {
		if len(buckets) > 0 {
			c.DurationBuckets = append([]float64(nil), buckets...)
		}
	}
}

// Starter 托管独立的 *prometheus.Registry（严禁使用全局 DefaultRegisterer），
// 实现 tenon.Module 与 tenon.HealthChecker，并提供 /metrics Handler 与 httpserver.Middleware。
type Starter struct {
	cfg      Config
	registry *prom.Registry

	requestsTotal   *prom.CounterVec
	requestDuration *prom.HistogramVec
	inFlight        prom.Gauge

	mu      sync.Mutex
	started bool
}

// New 通过三层配置覆盖创建独立隔离的 Prometheus Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	if len(cfg.DurationBuckets) == 0 {
		cfg.DurationBuckets = prom.DefBuckets
	}

	reg := prom.NewRegistry()
	if cfg.EnableGoCollector {
		reg.MustRegister(collectors.NewGoCollector())
	}
	if cfg.EnableProcessCollector {
		reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	}

	reqTotal := prom.NewCounterVec(prom.CounterOpts{
		Namespace: cfg.Namespace,
		Subsystem: cfg.Subsystem,
		Name:      "http_requests_total",
		Help:      "HTTP 请求总数",
	}, []string{"method", "route", "status"})

	reqDur := prom.NewHistogramVec(prom.HistogramOpts{
		Namespace: cfg.Namespace,
		Subsystem: cfg.Subsystem,
		Name:      "http_request_duration_seconds",
		Help:      "HTTP 请求处理耗时分布（秒）",
		Buckets:   cfg.DurationBuckets,
	}, []string{"method", "route", "status"})

	inFlight := prom.NewGauge(prom.GaugeOpts{
		Namespace: cfg.Namespace,
		Subsystem: cfg.Subsystem,
		Name:      "http_requests_in_flight",
		Help:      "当前正在处理的 HTTP 并发请求数",
	})

	reg.MustRegister(reqTotal, reqDur, inFlight)

	return &Starter{
		cfg:             cfg,
		registry:        reg,
		requestsTotal:   reqTotal,
		requestDuration: reqDur,
		inFlight:        inFlight,
	}, nil
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	cp := s.cfg
	cp.DurationBuckets = append([]float64(nil), s.cfg.DurationBuckets...)
	return cp
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string { return s.cfg.InstanceName }

// Registry 返回当前实例独立的 *prometheus.Registry，可供业务注册自定义指标。
func (s *Starter) Registry() *prom.Registry { return s.registry }

// Init 校验配置。
func (s *Starter) Init(context.Context) error { return s.cfg.Validate() }

// Start 标记指标模块就绪。
func (s *Starter) Start(context.Context) error {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	return nil
}

// Stop 幂等停止指标模块。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	s.started = false
	s.mu.Unlock()
	return nil
}

// HealthCheck 检查指标注册表是否就绪。
func (s *Starter) HealthCheck(context.Context) error {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		return errors.New("prometheus: starter not started")
	}
	return nil
}

// Handler 返回绑定到当前独立 Registry 的标准 /metrics HTTP Handler。
func (s *Starter) Handler() http.Handler {
	return promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{
		Registry: s.registry,
	})
}

// RegisterRoute 将指标端点（默认 GET /metrics）显式挂载到 Tenon httpserver.Router。
func (s *Starter) RegisterRoute(router httpserver.Router) {
	router.Handle("GET "+s.cfg.Path, s.Handler())
}

// OnInFlightChange 调整当前并发处理中的 HTTP 请求计数（供 ginserver 等外部适配层直接复用）。
func (s *Starter) OnInFlightChange(delta float64) {
	s.inFlight.Add(delta)
}

// ObserveRequest 记录单次 HTTP 请求总数与耗时分布（供 ginserver 等外部适配层按精准路由模板打点）。
func (s *Starter) ObserveRequest(method, route string, status int, duration time.Duration) {
	if strings.TrimSpace(route) == "" {
		route = "unmatched"
	}
	statusStr := strconv.Itoa(status)
	s.requestsTotal.WithLabelValues(method, route, statusStr).Inc()
	s.requestDuration.WithLabelValues(method, route, statusStr).Observe(duration.Seconds())
}

// Middleware 返回标准 Tenon HTTP 指标采集中间件。
// route 标签优先使用 Go 1.23+ r.Pattern，未命中路由时归一为 "unmatched"，防止高基数标签爆炸。
func (s *Starter) Middleware() httpserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.OnInFlightChange(1)
			defer s.OnInFlightChange(-1)

			start := time.Now()
			rec := &statusCapture{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)

			s.ObserveRequest(r.Method, strings.TrimSpace(r.Pattern), rec.status, time.Since(start))
		})
	}
}

type statusCapture struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusCapture) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status = code
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCapture) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCapture) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
