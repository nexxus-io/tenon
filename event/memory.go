package event

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// BusOption 定义 InMemoryBus 的配置选项。
type BusOption func(*InMemoryBus)

// WithAsync 设置是否异步分发事件（默认同步顺序执行）。
func WithAsync(async bool) BusOption {
	return func(b *InMemoryBus) {
		b.async = async
	}
}

// WithErrorHandler 设置异步分发模式下处理错误时的回调。
func WithErrorHandler(fn func(ctx context.Context, evt Event, err error)) BusOption {
	return func(b *InMemoryBus) {
		b.errHandler = fn
	}
}

type subscription struct {
	id      uint64
	handler Handler
}

// InMemoryBus 是并发安全的进程内事件总线最小默认实现。
type InMemoryBus struct {
	async      bool
	errHandler func(ctx context.Context, evt Event, err error)

	mu     sync.RWMutex
	closed bool
	nextID uint64
	subs   map[string][]subscription
	wg     sync.WaitGroup
}

// NewInMemoryBus 创建进程内事件总线实例。
func NewInMemoryBus(opts ...BusOption) *InMemoryBus {
	bus := &InMemoryBus{
		subs: make(map[string][]subscription),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(bus)
		}
	}
	return bus
}

// Subscribe 订阅指定主题，返回幂等的退订函数。
func (b *InMemoryBus) Subscribe(topic string, handler Handler) (func(), error) {
	trimmed := strings.TrimSpace(topic)
	if trimmed == "" {
		return nil, errors.New("event: topic cannot be empty")
	}
	if handler == nil {
		return nil, errors.New("event: handler cannot be nil")
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, ErrBusClosed
	}
	b.nextID++
	id := b.nextID
	b.subs[trimmed] = append(b.subs[trimmed], subscription{id: id, handler: handler})
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			list := b.subs[trimmed]
			for i, s := range list {
				if s.id == id {
					b.subs[trimmed] = append(list[:i], list[i+1:]...)
					break
				}
			}
			if len(b.subs[trimmed]) == 0 {
				delete(b.subs, trimmed)
			}
		})
	}
	return unsubscribe, nil
}

// Publish 发布事件到对应主题的所有订阅者。
func (b *InMemoryBus) Publish(ctx context.Context, evt Event) error {
	if evt == nil {
		return errors.New("event: event cannot be nil")
	}
	topic := strings.TrimSpace(evt.Topic())
	if topic == "" {
		return errors.New("event: event topic cannot be empty")
	}

	b.mu.RLock()
	if b.closed {
		b.mu.RUnlock()
		return ErrBusClosed
	}
	list := b.subs[topic]
	handlers := make([]Handler, len(list))
	for i, s := range list {
		handlers[i] = s.handler
	}
	if b.async && len(handlers) > 0 {
		b.wg.Add(len(handlers))
	}
	b.mu.RUnlock()

	if len(handlers) == 0 {
		return nil
	}

	if b.async {
		for _, h := range handlers {
			handler := h
			go func() {
				defer b.wg.Done()
				if err := handler(ctx, evt); err != nil && b.errHandler != nil {
					b.errHandler(ctx, evt, err)
				}
			}()
		}
		return nil
	}

	var errs []error
	for _, h := range handlers {
		if err := h(ctx, evt); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close 关闭事件总线，不再接收新事件，并等待在途异步处理器排空或 ctx 超时。
func (b *InMemoryBus) Close(ctx context.Context) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()

	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
