package gocron

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/cron"
)

func TestGocronFailFastValidation(t *testing.T) {
	if _, err := New(nil, WithLocation("Invalid/Zone")); err == nil {
		t.Fatal("expected fail-fast error for invalid location")
	}
	if _, err := New(nil, WithDefaultOverlap("bad-policy")); err == nil {
		t.Fatal("expected fail-fast error for invalid overlap policy")
	}
}

func TestGocronRegisterExecuteListRemoveAndShutdown(t *testing.T) {
	st, err := New(nil, WithInstanceName("cron-main"), WithLocation("UTC"), WithSeconds(true))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ cron.Scheduler = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	if err := st.HealthCheck(context.Background()); err == nil {
		t.Fatal("expected health check error before Start")
	}

	var ticks atomic.Int32
	spec := cron.JobSpec{
		Name:          "heartbeat",
		Schedule:      "* * * * * *", // 每秒触发
		Timeout:       2 * time.Second,
		OverlapPolicy: cron.OverlapSkipIfRunning,
		Run: func(context.Context) error {
			ticks.Add(1)
			return nil
		},
	}
	if err := st.Register(spec); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	// 重名任务必须 Fail-Fast 报错
	if err := st.Register(spec); err == nil {
		t.Fatal("expected duplicate job name error")
	}

	if err := st.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := st.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) && ticks.Load() == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if ticks.Load() == 0 {
		t.Fatal("expected cron job to execute at least once")
	}

	list := st.List()
	if len(list) != 1 || list[0].Name != "heartbeat" {
		t.Fatalf("unexpected job list: %+v", list)
	}

	if err := st.Remove("heartbeat"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if len(st.List()) != 0 {
		t.Fatal("expected empty job list after Remove")
	}

	if err := st.Stop(context.Background()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if err := st.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}
