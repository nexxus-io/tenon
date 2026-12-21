package kafka

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/event"
)

type fakeKafkaClient struct {
	mu       sync.Mutex
	pingErr  error
	produced []*kgo.Record
	incoming chan *kgo.Record
	closed   bool
}

func newFakeKafkaClient() *fakeKafkaClient {
	return &fakeKafkaClient{incoming: make(chan *kgo.Record, 16)}
}

func (f *fakeKafkaClient) Ping(context.Context) error { return f.pingErr }

func (f *fakeKafkaClient) ProduceSync(_ context.Context, rec *kgo.Record) error {
	f.mu.Lock()
	f.produced = append(f.produced, rec)
	f.mu.Unlock()
	// 同步回灌到消费通道以验证端到端编解码
	f.incoming <- rec
	return nil
}

func (f *fakeKafkaClient) PollRecords(ctx context.Context) ([]*kgo.Record, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case rec := <-f.incoming:
		return []*kgo.Record{rec}, nil
	}
}

func (f *fakeKafkaClient) AddConsumeTopics(...string) {}

func (f *fakeKafkaClient) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func TestKafkaFailFastAndMultiInstance(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when brokers missing")
	}
	if _, err := New(nil, WithBrokers("10.0.0.50:9092"), WithSASL("SCRAM-SHA-256", "user", "")); err == nil {
		t.Fatal("expected fail-fast error when SASL password missing")
	}
	if _, err := New(nil, WithBrokers("10.0.0.50:9092"), WithAutoOffsetReset("invalid")); err == nil {
		t.Fatal("expected fail-fast error for invalid auto_offset_reset")
	}

	// 未配置 ConsumerGroup 时调用 Subscribe 必须 Fail-Fast 报错
	producerOnly, err := New(nil, WithBrokers("10.0.0.50:9092"))
	if err != nil {
		t.Fatalf("New producerOnly failed: %v", err)
	}
	if _, err := producerOnly.Subscribe("orders", func(context.Context, event.Event) error { return nil }); err == nil {
		t.Fatal("expected fail-fast error when Subscribe without consumer_group")
	}

	// 验证多实例配置隔离
	src := config.NewMemorySource("cfg", map[string]any{
		"kafka": map[string]any{
			"orders": map[string]any{"brokers": []string{"10.0.0.50:9092"}, "consumer_group": "orders-cg"},
			"audit":  map[string]any{"brokers": []string{"10.0.0.51:9092"}, "consumer_group": "audit-cg"},
		},
	})
	k1, err := New(src.Sub("kafka.orders"), WithInstanceName("kafka-orders"))
	if err != nil {
		t.Fatalf("New k1 failed: %v", err)
	}
	k2, err := New(src.Sub("kafka.audit"), WithInstanceName("kafka-audit"))
	if err != nil {
		t.Fatalf("New k2 failed: %v", err)
	}
	if k1.Name() == k2.Name() || k1.Config().ConsumerGroup == k2.Config().ConsumerGroup {
		t.Fatal("expected isolated kafka instances")
	}
}

func TestKafkaPublishPartitionKeyHeadersAndConsumeDrain(t *testing.T) {
	st, err := New(nil,
		WithBrokers("10.0.0.50:9092"),
		WithConsumerGroup("tenon-workers"),
		WithSASL("PLAIN", "tenon", "secret"),
		WithTLS(true, false),
	)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ event.Bus = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	// 校验 BuildKgoOptions 正确构建 SASL/TLS/Group
	if opts, err := st.Config().BuildKgoOptions([]string{"user.events"}); err != nil || len(opts) == 0 {
		t.Fatalf("BuildKgoOptions failed: err=%v len=%d", err, len(opts))
	}

	fake := newFakeKafkaClient()
	st.factory = func(Config, []string) (kafkaClient, *kgo.Client, error) { return fake, nil, nil }

	received := make(chan event.Envelope, 1)
	unsub, err := st.Subscribe("user.events", func(_ context.Context, evt event.Event) error {
		if env, ok := evt.(event.Envelope); ok {
			received <- env
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	defer unsub()

	ctx := context.Background()
	if err := st.HealthCheck(ctx); err == nil {
		t.Fatal("expected health check error before Start")
	}
	if err := st.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := st.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	pubEvt := event.Envelope{
		ID:         "evt-001",
		EventTopic: "user.events",
		OccurredAt: time.Now().UTC(),
		Payload:    map[string]string{"action": "created"},
		Metadata: map[string]string{
			MetaPartitionKey: "usr_42",
			"x-trace-id":     "trace-99",
		},
	}
	if err := st.Publish(ctx, pubEvt); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	select {
	case got := <-received:
		if got.ID != "evt-001" || got.Metadata[MetaPartitionKey] != "usr_42" || got.Metadata["x-trace-id"] != "trace-99" {
			t.Fatalf("unexpected consumed envelope: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for consumed kafka event")
	}

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := st.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if !fake.closed {
		t.Fatal("expected underlying kafka client closed on Stop")
	}
	if err := st.Publish(ctx, pubEvt); !errors.Is(err, event.ErrBusClosed) {
		t.Fatalf("expected ErrBusClosed after Stop, got %v", err)
	}
}
