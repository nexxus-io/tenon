// Package gocron 提供 Tenon 的定时任务调度 Starter（基于 gocron/v2），实现 cron.Scheduler、tenon.Module 与 HealthChecker。
package gocron

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gc "github.com/go-co-op/gocron/v2"

	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/cron"
)

// Config 定义 gocron Starter 的配置结构。
type Config struct {
	InstanceName   string             `json:"instance_name"`
	Location       string             `json:"location"`
	DefaultOverlap cron.OverlapPolicy `json:"default_overlap"`
	WithSeconds    bool               `json:"with_seconds"`
}

// DefaultConfig 返回 gocron Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:   "gocron",
		Location:       "UTC",
		DefaultOverlap: cron.OverlapSkipIfRunning,
		WithSeconds:    false,
	}
}

// Validate 执行 Fail-Fast 校验。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("gocron: instance_name cannot be empty")
	}
	locName := strings.TrimSpace(c.Location)
	if locName == "" {
		return errors.New("gocron: location cannot be empty")
	}
	if _, err := time.LoadLocation(locName); err != nil {
		return fmt.Errorf("gocron: invalid location %q: %w", c.Location, err)
	}
	if c.DefaultOverlap != "" && c.DefaultOverlap != cron.OverlapAllow && c.DefaultOverlap != cron.OverlapSkipIfRunning {
		return fmt.Errorf("gocron: invalid default_overlap %q", c.DefaultOverlap)
	}
	return nil
}

// Option 定义 gocron Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithLocation(location string) Option {
	return func(c *Config) { c.Location = strings.TrimSpace(location) }
}

func WithDefaultOverlap(policy cron.OverlapPolicy) Option {
	return func(c *Config) { c.DefaultOverlap = policy }
}

func WithSeconds(enable bool) Option {
	return func(c *Config) { c.WithSeconds = enable }
}

type jobEntry struct {
	spec    cron.JobSpec
	overlap cron.OverlapPolicy
	job     gc.Job
	running atomic.Bool
	lastRun atomic.Int64 // unix nano
}

// Starter 是基于 gocron/v2 的定时任务调度器，实现 cron.Scheduler、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg     Config
	errHook func(name string, err error)

	mu        sync.Mutex
	scheduler gc.Scheduler
	started   bool
	jobs      map[string]*jobEntry
}

// New 通过三层配置覆盖创建 gocron Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	if cfg.DefaultOverlap == "" {
		cfg.DefaultOverlap = cron.OverlapSkipIfRunning
	}
	return &Starter{
		cfg:  cfg,
		jobs: make(map[string]*jobEntry),
	}, nil
}

// SetErrorHandler 设置任务执行返回错误时的观测回调。
func (s *Starter) SetErrorHandler(fn func(name string, err error)) {
	s.mu.Lock()
	s.errHook = fn
	s.mu.Unlock()
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	return s.cfg
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Init 校验配置合法性。
func (s *Starter) Init(context.Context) error {
	return s.cfg.Validate()
}

// Register 注册定时任务。支持在 Start 之前或之后动态注册，重名立即 Fail-Fast 报错。
func (s *Starter) Register(spec cron.JobSpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	name := strings.TrimSpace(spec.Name)
	overlap := spec.OverlapPolicy
	if overlap == "" {
		overlap = s.cfg.DefaultOverlap
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.jobs[name]; exists {
		return fmt.Errorf("gocron: duplicate job name %q", name)
	}

	entry := &jobEntry{
		spec:    spec,
		overlap: overlap,
	}

	if s.started && s.scheduler != nil {
		job, err := s.scheduleEntryLocked(entry)
		if err != nil {
			return err
		}
		entry.job = job
	}

	s.jobs[name] = entry
	return nil
}

// Remove 移除指定名称的定时任务。
func (s *Starter) Remove(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("gocron: job name cannot be empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, exists := s.jobs[trimmed]
	if !exists {
		return fmt.Errorf("gocron: job %q not found", trimmed)
	}
	if s.scheduler != nil && entry.job != nil {
		if err := s.scheduler.RemoveJob(entry.job.ID()); err != nil {
			return fmt.Errorf("gocron: remove job %q failed: %w", trimmed, err)
		}
	}
	delete(s.jobs, trimmed)
	return nil
}

// List 返回所有已注册任务的状态摘要（按名称字典序排列）。
func (s *Starter) List() []cron.JobInfo {
	s.mu.Lock()
	entries := make([]*jobEntry, 0, len(s.jobs))
	for _, e := range s.jobs {
		entries = append(entries, e)
	}
	s.mu.Unlock()

	result := make([]cron.JobInfo, 0, len(entries))
	for _, e := range entries {
		info := cron.JobInfo{
			Name:     strings.TrimSpace(e.spec.Name),
			Schedule: e.spec.Schedule,
			Running:  e.running.Load(),
			Overlap:  e.overlap,
		}
		if nanos := e.lastRun.Load(); nanos > 0 {
			info.LastRun = time.Unix(0, nanos).UTC()
		}
		if e.job != nil {
			if next, err := e.job.NextRun(); err == nil {
				info.NextRun = next
			}
		}
		result = append(result, info)
	}

	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Start 启动底层 gocron 调度器并加载所有已注册任务。
func (s *Starter) Start(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		return errors.New("gocron: starter already started")
	}

	loc, err := time.LoadLocation(s.cfg.Location)
	if err != nil {
		return fmt.Errorf("gocron: load location %q failed: %w", s.cfg.Location, err)
	}

	sched, err := gc.NewScheduler(gc.WithLocation(loc))
	if err != nil {
		return fmt.Errorf("gocron: create scheduler failed: %w", err)
	}
	s.scheduler = sched

	for _, entry := range s.jobs {
		job, regErr := s.scheduleEntryLocked(entry)
		if regErr != nil {
			_ = sched.Shutdown()
			s.scheduler = nil
			return regErr
		}
		entry.job = job
	}

	sched.Start()
	s.started = true
	return nil
}

// Stop 幂等优雅停机，等待在途任务退出。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	if !s.started || s.scheduler == nil {
		s.mu.Unlock()
		return nil
	}
	sched := s.scheduler
	s.scheduler = nil
	s.started = false
	for _, e := range s.jobs {
		e.job = nil
	}
	s.mu.Unlock()

	if err := sched.Shutdown(); err != nil {
		return fmt.Errorf("gocron: shutdown failed: %w", err)
	}
	return nil
}

// HealthCheck 检查调度器是否处于运行状态。
func (s *Starter) HealthCheck(context.Context) error {
	s.mu.Lock()
	started := s.started
	sched := s.scheduler
	s.mu.Unlock()

	if !started || sched == nil {
		return errors.New("gocron: starter not started")
	}
	return nil
}

func (s *Starter) scheduleEntryLocked(entry *jobEntry) (gc.Job, error) {
	opts := []gc.JobOption{
		gc.WithName(strings.TrimSpace(entry.spec.Name)),
	}
	if entry.overlap == cron.OverlapSkipIfRunning {
		opts = append(opts, gc.WithSingletonMode(gc.LimitModeReschedule))
	}

	taskFn := func() {
		entry.running.Store(true)
		entry.lastRun.Store(time.Now().UTC().UnixNano())
		defer entry.running.Store(false)

		ctx := context.Background()
		var cancel context.CancelFunc
		if entry.spec.Timeout > 0 {
			ctx, cancel = context.WithTimeout(ctx, entry.spec.Timeout)
			defer cancel()
		}

		if err := entry.spec.Run(ctx); err != nil {
			s.mu.Lock()
			hook := s.errHook
			s.mu.Unlock()
			if hook != nil {
				hook(entry.spec.Name, err)
			}
		}
	}

	job, err := s.scheduler.NewJob(
		gc.CronJob(entry.spec.Schedule, s.cfg.WithSeconds),
		gc.NewTask(taskFn),
		opts...,
	)
	if err != nil {
		return nil, fmt.Errorf("gocron: schedule job %q (%q) failed: %w", entry.spec.Name, entry.spec.Schedule, err)
	}
	return job, nil
}
