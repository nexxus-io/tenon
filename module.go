package tenon

import (
	"context"
	"time"
)

// Module 定义受 Tenon App 托管的模块生命周期接口。
// 所有 Starter 与业务 Module 均通过构造函数显式创建后注册到 App，严禁使用 init() 隐式注册。
type Module interface {
	// Name 返回模块唯一名称，用于日志、错误追踪及重复注册校验。
	Name() string
	// Init 执行模块初始化（配置校验、依赖准备等），按注册正序调用。
	Init(ctx context.Context) error
	// Start 启动模块（建立连接、监听端口、启动后台任务等），按注册正序调用。
	Start(ctx context.Context) error
	// Stop 优雅停止模块并释放资源，按注册逆序调用。
	Stop(ctx context.Context) error
}

// HealthChecker 为可选健康检查扩展接口。
// 已注册到 App 的 Module 若实现该接口，将在 App.HealthCheck 时自动纳入检查。
type HealthChecker interface {
	HealthCheck(ctx context.Context) error
}

// HealthCheckFunc 将普通函数适配为 HealthChecker。
type HealthCheckFunc func(ctx context.Context) error

// HealthCheck 实现 HealthChecker 接口。
func (f HealthCheckFunc) HealthCheck(ctx context.Context) error {
	return f(ctx)
}

// HealthStatus 表示组件或应用的健康状态。
type HealthStatus string

const (
	// HealthStatusUp 表示健康可用。
	HealthStatusUp HealthStatus = "up"
	// HealthStatusDown 表示异常不可用。
	HealthStatusDown HealthStatus = "down"
)

// ComponentHealth 记录单个组件的健康检查结果。
type ComponentHealth struct {
	Status    HealthStatus `json:"status"`
	Error     string       `json:"error,omitempty"`
	LatencyMs int64        `json:"latency_ms"`
}

// HealthReport 表示应用整体的健康检查报告。
type HealthReport struct {
	Status     HealthStatus               `json:"status"`
	CheckedAt  time.Time                  `json:"checked_at"`
	Components map[string]ComponentHealth `json:"components"`
}
