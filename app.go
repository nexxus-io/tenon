package tenon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const defaultShutdownTimeout = 15 * time.Second

// App 是 Tenon 应用的极简启动器与生命周期托管容器。
type App struct {
	name            string
	logger          *slog.Logger
	shutdownTimeout time.Duration
	signals         []os.Signal

	mu           sync.Mutex
	modules      []Module
	moduleNames  map[string]struct{}
	healthChecks map[string]HealthChecker
	started      []Module
	running      bool
	stopped      bool
	initErr      error
}

// AppOption 定义 App 的代码级配置选项。
type AppOption func(*App)

// WithName 设置应用名称。
func WithName(name string) AppOption {
	return func(a *App) {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			a.name = trimmed
		}
	}
}

// WithLogger 设置应用日志器。
func WithLogger(logger *slog.Logger) AppOption {
	return func(a *App) {
		if logger != nil {
			a.logger = logger
		}
	}
}

// WithShutdownTimeout 设置优雅停机超时时间。
func WithShutdownTimeout(d time.Duration) AppOption {
	return func(a *App) {
		if d > 0 {
			a.shutdownTimeout = d
		}
	}
}

// WithSignals 设置触发优雅停机的操作系统信号列表。
func WithSignals(sigs ...os.Signal) AppOption {
	return func(a *App) {
		if len(sigs) > 0 {
			a.signals = append([]os.Signal(nil), sigs...)
		}
	}
}

// WithModules 在构造 App 时显式注册模块。
// 若存在非法或重名模块，错误将在 Start/Run 时立即 Fail-Fast 返回。
func WithModules(mods ...Module) AppOption {
	return func(a *App) {
		if err := a.Use(mods...); err != nil {
			a.initErr = errors.Join(a.initErr, err)
		}
	}
}

// WithHealthCheck 注册独立健康检查项。
func WithHealthCheck(name string, fn HealthCheckFunc) AppOption {
	return func(a *App) {
		if err := a.RegisterHealthCheck(name, fn); err != nil {
			a.initErr = errors.Join(a.initErr, err)
		}
	}
}

// NewApp 创建 Tenon 应用实例。
func NewApp(opts ...AppOption) *App {
	app := &App{
		name:            "tenon-app",
		logger:          slog.Default(),
		shutdownTimeout: defaultShutdownTimeout,
		signals:         []os.Signal{syscall.SIGINT, syscall.SIGTERM},
		moduleNames:     make(map[string]struct{}),
		healthChecks:    make(map[string]HealthChecker),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(app)
		}
	}
	return app
}

// Name 返回应用名称。
func (a *App) Name() string {
	return a.name
}

// Use 显式注册一个或多个模块，按注册顺序依次 Init 与 Start，停机时按逆序 Stop。
func (a *App) Use(mods ...Module) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.running {
		return errors.New("tenon: cannot register module after app started")
	}

	for _, mod := range mods {
		if mod == nil {
			return errors.New("tenon: module cannot be nil")
		}
		name := strings.TrimSpace(mod.Name())
		if name == "" {
			return errors.New("tenon: module name cannot be empty")
		}
		if _, exists := a.moduleNames[name]; exists {
			return fmt.Errorf("tenon: duplicate module name %q", name)
		}
		a.moduleNames[name] = struct{}{}
		a.modules = append(a.modules, mod)
	}
	return nil
}

// RegisterHealthCheck 注册独立的健康检查项。
func (a *App) RegisterHealthCheck(name string, checker HealthChecker) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("tenon: health check name cannot be empty")
	}
	if checker == nil {
		return fmt.Errorf("tenon: health checker %q cannot be nil", trimmed)
	}
	if _, exists := a.healthChecks[trimmed]; exists {
		return fmt.Errorf("tenon: duplicate health check name %q", trimmed)
	}
	a.healthChecks[trimmed] = checker
	return nil
}

// Start 按注册正序执行所有模块的 Init 与 Start。
// 若某个模块 Start 失败，将自动按逆序回滚 Stop 已成功启动的模块。
func (a *App) Start(ctx context.Context) error {
	a.mu.Lock()
	if a.initErr != nil {
		err := a.initErr
		a.mu.Unlock()
		return err
	}
	if a.running {
		a.mu.Unlock()
		return errors.New("tenon: app already started")
	}
	mods := append([]Module(nil), a.modules...)
	a.running = true
	a.stopped = false
	a.started = nil
	a.mu.Unlock()

	// 1. 正序执行 Init
	for _, mod := range mods {
		if err := mod.Init(ctx); err != nil {
			a.mu.Lock()
			a.running = false
			a.mu.Unlock()
			return fmt.Errorf("tenon: module %q init failed: %w", mod.Name(), err)
		}
	}

	// 2. 正序执行 Start；失败时自动逆序回滚已启动模块
	var started []Module
	for _, mod := range mods {
		if err := mod.Start(ctx); err != nil {
			rollbackCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
			rollbackErr := a.stopModules(rollbackCtx, started)
			cancel()

			a.mu.Lock()
			a.running = false
			a.started = nil
			a.mu.Unlock()

			startErr := fmt.Errorf("tenon: module %q start failed: %w", mod.Name(), err)
			if rollbackErr != nil {
				return errors.Join(startErr, fmt.Errorf("tenon: rollback failed: %w", rollbackErr))
			}
			return startErr
		}
		started = append(started, mod)
	}

	a.mu.Lock()
	a.started = started
	a.mu.Unlock()
	a.logger.Info("tenon app started", slog.String("app", a.name), slog.Int("modules", len(started)))
	return nil
}

// Stop 按注册逆序优雅停止所有已启动的模块。
// Stop 是幂等的；单个模块关闭失败不会阻断后续模块释放资源，所有错误会聚合返回。
func (a *App) Stop(ctx context.Context) error {
	a.mu.Lock()
	if !a.running || a.stopped {
		a.mu.Unlock()
		return nil
	}
	started := append([]Module(nil), a.started...)
	a.stopped = true
	a.running = false
	a.started = nil
	a.mu.Unlock()

	err := a.stopModules(ctx, started)
	a.logger.Info("tenon app stopped", slog.String("app", a.name))
	return err
}

// Run 启动应用并阻塞等待 ctx 取消或系统退出信号，随后在 shutdownTimeout 内优雅停机。
func (a *App) Run(ctx context.Context) error {
	if err := a.Start(ctx); err != nil {
		return err
	}

	sigCtx, stopSig := signal.NotifyContext(ctx, a.signals...)
	defer stopSig()

	<-sigCtx.Done()

	stopCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer cancel()
	return a.Stop(stopCtx)
}

// HealthCheck 聚合所有实现了 HealthChecker 的已注册模块与显式注册的健康检查项。
func (a *App) HealthCheck(ctx context.Context) HealthReport {
	a.mu.Lock()
	checkers := make(map[string]HealthChecker, len(a.healthChecks)+len(a.modules))
	for _, mod := range a.modules {
		if hc, ok := mod.(HealthChecker); ok {
			checkers[mod.Name()] = hc
		}
	}
	for name, hc := range a.healthChecks {
		checkers[name] = hc
	}
	a.mu.Unlock()

	report := HealthReport{
		Status:     HealthStatusUp,
		CheckedAt:  time.Now().UTC(),
		Components: make(map[string]ComponentHealth, len(checkers)),
	}

	for name, hc := range checkers {
		start := time.Now()
		err := hc.HealthCheck(ctx)
		latency := time.Since(start).Milliseconds()

		comp := ComponentHealth{
			Status:    HealthStatusUp,
			LatencyMs: latency,
		}
		if err != nil {
			comp.Status = HealthStatusDown
			comp.Error = err.Error()
			report.Status = HealthStatusDown
		}
		report.Components[name] = comp
	}

	return report
}

func (a *App) stopModules(ctx context.Context, started []Module) error {
	var errs []error
	for i := len(started) - 1; i >= 0; i-- {
		mod := started[i]
		if err := mod.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("tenon: module %q stop failed: %w", mod.Name(), err))
		}
	}
	return errors.Join(errs...)
}
