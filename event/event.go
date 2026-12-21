package event

import (
	"context"
	"errors"
	"time"
)

// ErrBusClosed 表示事件总线已关闭，不再接收新事件。
var ErrBusClosed = errors.New("event: bus is closed")

// Event 定义领域或系统事件接口。
type Event interface {
	Topic() string
}

// Envelope 是通用的事件信封默认实现。
type Envelope struct {
	ID         string            `json:"id,omitempty"`
	EventTopic string            `json:"topic"`
	OccurredAt time.Time         `json:"occurred_at"`
	Payload    any               `json:"payload,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

// Topic 实现 Event 接口。
func (e Envelope) Topic() string {
	return e.EventTopic
}

// NewEnvelope 构造带时间戳的标准事件信封。
func NewEnvelope(topic string, payload any) Envelope {
	return Envelope{
		EventTopic: topic,
		OccurredAt: time.Now().UTC(),
		Payload:    payload,
	}
}

// Handler 定义事件处理函数。
type Handler func(ctx context.Context, evt Event) error

// Publisher 定义事件发布 SPI。
type Publisher interface {
	Publish(ctx context.Context, evt Event) error
}

// Subscriber 定义事件订阅 SPI。
type Subscriber interface {
	Subscribe(topic string, handler Handler) (unsubscribe func(), err error)
}

// Bus 组合事件发布、订阅与优雅关闭能力。
type Bus interface {
	Publisher
	Subscriber
	Close(ctx context.Context) error
}
