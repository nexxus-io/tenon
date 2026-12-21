package tenon

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

type stubModule struct {
	name      string
	mu        *sync.Mutex
	events    *[]string
	initErr   error
	startErr  error
	stopErr   error
	healthErr error
}

func (m *stubModule) Name() string { return m.name }

func (m *stubModule) record(action string) {
	if m.events == nil {
		return
	}
	m.mu.Lock()
	*m.events = append(*m.events, m.name+":"+action)
	m.mu.Unlock()
}

func (m *stubModule) Init(context.Context) error {
	m.record("init")
	return m.initErr
}

func (m *stubModule) Start(context.Context) error {
	m.record("start")
	return m.startErr
}

func (m *stubModule) Stop(context.Context) error {
	m.record("stop")
	return m.stopErr
}

func (m *stubModule) HealthCheck(context.Context) error {
	return m.healthErr
}

func TestAppLifecycleOrderAndIdempotentStop(t *testing.T) {
	var mu sync.Mutex
	var events []string

	m1 := &stubModule{name: "db", mu: &mu, events: &events}
	m2 := &stubModule{name: "cache", mu: &mu, events: &events}
	m3 := &stubModule{name: "http", mu: &mu, events: &events}

	app := NewApp(WithName("demo"), WithShutdownTimeout(2*time.Second))
	if err := app.Use(m1, m2, m3); err != nil {
		t.Fatalf("Use failed: %v", err)
	}

	ctx := context.Background()
	if err := app.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := app.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	// 再次调用 Stop 必须幂等，不重复触发模块 Stop
	if err := app.Stop(ctx); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}

	want := []string{
		"db:init", "cache:init", "http:init",
		"db:start", "cache:start", "http:start",
		"http:stop", "cache:stop", "db:stop",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("lifecycle order mismatch:\ngot:  %v\nwant: %v", events, want)
	}
}

func TestAppStartFailureRollsBackStartedModules(t *testing.T) {
	var mu sync.Mutex
	var events []string
	boom := errors.New("bind port failed")

	m1 := &stubModule{name: "db", mu: &mu, events: &events}
	m2 := &stubModule{name: "cache", mu: &mu, events: &events}
	m3 := &stubModule{name: "http", mu: &mu, events: &events, startErr: boom}

	app := NewApp(WithModules(m1, m2, m3))
	err := app.Start(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got: %v", err)
	}

	want := []string{
		"db:init", "cache:init", "http:init",
		"db:start", "cache:start", "http:start",
		"cache:stop", "db:stop",
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("rollback order mismatch:\ngot:  %v\nwant: %v", events, want)
	}
}

func TestAppStopAggregatesAllErrors(t *testing.T) {
	err1 := errors.New("close db failed")
	err2 := errors.New("close cache failed")
	m1 := &stubModule{name: "db", stopErr: err1}
	m2 := &stubModule{name: "cache", stopErr: err2}

	app := NewApp(WithModules(m1, m2))
	if err := app.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	err := app.Stop(context.Background())
	if !errors.Is(err, err1) || !errors.Is(err, err2) {
		t.Fatalf("expected aggregated errors, got: %v", err)
	}
}

func TestAppRegistrationFailFast(t *testing.T) {
	app := NewApp()
	if err := app.Use(nil); err == nil {
		t.Fatal("expected error for nil module")
	}
	if err := app.Use(&stubModule{name: "  "}); err == nil {
		t.Fatal("expected error for empty module name")
	}
	if err := app.Use(&stubModule{name: "dup"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := app.Use(&stubModule{name: "dup"}); err == nil {
		t.Fatal("expected error for duplicate module name")
	}
}

func TestAppHealthCheckAggregation(t *testing.T) {
	m1 := &stubModule{name: "postgres"}
	m2 := &stubModule{name: "valkey", healthErr: errors.New("connection refused")}

	app := NewApp(
		WithModules(m1, m2),
		WithHealthCheck("custom", func(context.Context) error { return nil }),
	)

	report := app.HealthCheck(context.Background())
	if report.Status != HealthStatusDown {
		t.Fatalf("expected overall status down, got %q", report.Status)
	}
	if report.Components["postgres"].Status != HealthStatusUp {
		t.Fatalf("expected postgres up, got %+v", report.Components["postgres"])
	}
	if report.Components["valkey"].Status != HealthStatusDown || report.Components["valkey"].Error == "" {
		t.Fatalf("expected valkey down with error, got %+v", report.Components["valkey"])
	}
	if report.Components["custom"].Status != HealthStatusUp {
		t.Fatalf("expected custom up, got %+v", report.Components["custom"])
	}
}

func TestAppRunGracefulShutdownOnContextCancel(t *testing.T) {
	var mu sync.Mutex
	var events []string
	m := &stubModule{name: "worker", mu: &mu, events: &events}

	app := NewApp(WithModules(m), WithShutdownTimeout(2*time.Second))
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit in time")
	}

	want := []string{"worker:init", "worker:start", "worker:stop"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("unexpected events: got %v want %v", events, want)
	}
}
