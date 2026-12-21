package cron

import (
	"context"
	"errors"
	"strings"
	"time"
)

// OverlapPolicy 定义同一任务上次执行尚未结束时的并发重叠策略。
type OverlapPolicy string

const (
	// OverlapAllow 允许同一任务并发重叠执行。
	OverlapAllow OverlapPolicy = "allow"
	// OverlapSkipIfRunning 若上次执行仍在进行则跳过本次触发。
	OverlapSkipIfRunning OverlapPolicy = "skip_if_running"
)

// JobFunc 定义定时任务执行函数。
type JobFunc func(ctx context.Context) error

// JobSpec 定义定时任务注册规格。
type JobSpec struct {
	Name          string
	Schedule      string
	Timeout       time.Duration
	OverlapPolicy OverlapPolicy
	Run           JobFunc
}

// Validate 校验定时任务必填参数（Fail-Fast）。
func (s JobSpec) Validate() error {
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("cron: job name cannot be empty")
	}
	if strings.TrimSpace(s.Schedule) == "" {
		return errors.New("cron: job schedule cannot be empty")
	}
	if s.Run == nil {
		return errors.New("cron: job run func cannot be nil")
	}
	if s.Timeout < 0 {
		return errors.New("cron: job timeout cannot be negative")
	}
	if s.OverlapPolicy != "" && s.OverlapPolicy != OverlapAllow && s.OverlapPolicy != OverlapSkipIfRunning {
		return errors.New("cron: invalid overlap policy")
	}
	return nil
}

// JobInfo 描述已注册定时任务的运行状态摘要。
type JobInfo struct {
	Name     string        `json:"name"`
	Schedule string        `json:"schedule"`
	NextRun  time.Time     `json:"next_run,omitempty"`
	LastRun  time.Time     `json:"last_run,omitempty"`
	Running  bool          `json:"running"`
	Overlap  OverlapPolicy `json:"overlap_policy,omitempty"`
}

// Scheduler 定义定时任务调度器 SPI（由 starters/gocron 等实现）。
type Scheduler interface {
	Register(spec JobSpec) error
	Remove(name string) error
	List() []JobInfo
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}
