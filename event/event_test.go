package event

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestInMemoryBusSyncPublishSubscribeAndUnsubscribe(t *testing.T) {
	bus := NewInMemoryBus()
	var count atomic.Int32

	unsub, err := bus.Subscribe("user.created", func(_ context.Context, evt Event) error {
		count.Add(1)
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}

	if err := bus.Publish(context.Background(), NewEnvelope("user.created", "u1")); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	if count.Load() != 1 {
		t.Fatalf("expected 1 call, got %d", count.Load())
	}

	unsub()
	if err := bus.Publish(context.Background(), NewEnvelope("user.created", "u2")); err != nil {
		t.Fatalf("Publish after unsub failed: %v", err)
	}
	if count.Load() != 1 {
		t.Fatalf("expected count to stay 1 after unsub, got %d", count.Load())
	}
}

func TestInMemoryBusAsyncCloseDrainsHandlers(t *testing.T) {
	var handled atomic.Int32
	var errCount atomic.Int32
	boom := errors.New("handler boom")

	bus := NewInMemoryBus(
		WithAsync(true),
		WithErrorHandler(func(_ context.Context, _ Event, err error) {
			if errors.Is(err, boom) {
				errCount.Add(1)
			}
		}),
	)

	_, err := bus.Subscribe("audit.log", func(context.Context, Event) error {
		time.Sleep(20 * time.Millisecond)
		handled.Add(1)
		return boom
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}

	for range 5 {
		if err := bus.Publish(context.Background(), NewEnvelope("audit.log", nil)); err != nil {
			t.Fatalf("Publish failed: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := bus.Close(ctx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	if handled.Load() != 5 || errCount.Load() != 5 {
		t.Fatalf("expected 5 drained handlers and 5 errors, got handled=%d errs=%d", handled.Load(), errCount.Load())
	}

	if err := bus.Publish(context.Background(), NewEnvelope("audit.log", nil)); !errors.Is(err, ErrBusClosed) {
		t.Fatalf("expected ErrBusClosed after close, got %v", err)
	}
}
