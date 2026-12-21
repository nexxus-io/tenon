package config

import (
	"context"
	"fmt"
)

// ConfigSource 定义外部配置源 SPI（由 starters/nacos、本地配置加载器等实现）。
type ConfigSource interface {
	// Name 返回配置源名称（如 "nacos"、"yaml"、"memory"）。
	Name() string
	// Decode 将当前配置视图解码覆盖到 target 指向的结构体指针，
	// 外部配置中未提供的字段保持 target 原值不变。
	Decode(target any) error
	// Sub 返回指定点分路径（如 "valkey.auth"、"postgres.primary"）下的子配置视图，
	// 支撑同一 Starter 的多实例隔离配置。
	Sub(key string) ConfigSource
	// Watch 注册配置热更新回调，返回取消监听函数。
	Watch(ctx context.Context, onChange func(ConfigSource)) (cancel func(), err error)
}

// Validator 定义配置 Fail-Fast 校验接口。
// Starter 配置结构体实现该接口后，在 Bind 阶段自动执行校验。
type Validator interface {
	Validate() error
}

// Option 表示代码级 Functional Option，拥有最高配置覆盖优先级。
type Option[T any] func(*T)

// Bind 按严格三层优先级加载并校验配置：
// 1. Starter 内置默认值（defaults）
// 2. 外部配置源覆盖（src，若为 nil 则跳过）
// 3. 代码级 Functional Options（opts，优先级最高）
// 4. 若配置类型实现 Validator，自动执行 Fail-Fast 校验。
func Bind[T any](defaults T, src ConfigSource, opts ...Option[T]) (T, error) {
	cfg := defaults

	if src != nil {
		if err := src.Decode(&cfg); err != nil {
			var zero T
			return zero, fmt.Errorf("config: decode from %q failed: %w", src.Name(), err)
		}
	}

	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	if v, ok := any(&cfg).(Validator); ok {
		if err := v.Validate(); err != nil {
			var zero T
			return zero, fmt.Errorf("config: validation failed: %w", err)
		}
	} else if v, ok := any(cfg).(Validator); ok {
		if err := v.Validate(); err != nil {
			var zero T
			return zero, fmt.Errorf("config: validation failed: %w", err)
		}
	}

	return cfg, nil
}

type emptySource struct{}

// EmptySource 返回一个空配置源：Decode 为 no-op，Sub 返回自身，Watch 返回空取消函数。
func EmptySource() ConfigSource {
	return emptySource{}
}

func (emptySource) Name() string { return "empty" }

func (emptySource) Decode(any) error { return nil }

func (e emptySource) Sub(string) ConfigSource { return e }

func (emptySource) Watch(context.Context, func(ConfigSource)) (func(), error) {
	return func() {}, nil
}
