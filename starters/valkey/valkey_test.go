package valkey

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	vk "github.com/valkey-io/valkey-go"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
)

type fakeValkeyHandle struct {
	pingErr error
	closed  atomic.Int32
}

func (f *fakeValkeyHandle) Ping(context.Context) error { return f.pingErr }
func (f *fakeValkeyHandle) Close()                     { f.closed.Add(1) }

func TestValkeyFailFastAndPasswordPolicy(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when addrs missing")
	}
	// 默认密码必填
	if _, err := New(nil, WithAddrs("10.0.0.30:6379")); err == nil {
		t.Fatal("expected fail-fast error when password is empty")
	}
	// 显式允许空密码可放行
	if _, err := New(nil, WithAddrs("10.0.0.30:6379"), WithAllowEmptyPassword(true)); err != nil {
		t.Fatalf("unexpected error with AllowEmptyPassword: %v", err)
	}
	// 负数 DB 必须报错
	if _, err := New(nil, WithAddrs("10.0.0.30:6379"), WithPassword("secret"), WithDB(-1)); err == nil {
		t.Fatal("expected fail-fast error for negative db")
	}
}

func TestValkeyMultiInstanceDBIsolation(t *testing.T) {
	src := config.NewMemorySource("cfg", map[string]any{
		"valkey": map[string]any{
			"auth": map[string]any{
				"addrs":    []string{"10.0.0.30:6379"},
				"password": "auth-secret",
				"db":       0,
			},
			"cache": map[string]any{
				"addrs":              []string{"10.0.0.31:6379"},
				"password":           "cache-secret",
				"db":                 1,
				"conn_write_timeout": "8s",
			},
		},
	})

	authVK, err := New(
		src.Sub("valkey.auth"),
		WithInstanceName("valkey-auth"),
		WithDialTimeout(3*time.Second),
	)
	if err != nil {
		t.Fatalf("New auth valkey failed: %v", err)
	}
	cacheVK, err := New(
		src.Sub("valkey.cache"),
		WithInstanceName("valkey-cache"),
	)
	if err != nil {
		t.Fatalf("New cache valkey failed: %v", err)
	}

	authOpt := authVK.Config().BuildClientOption()
	cacheOpt := cacheVK.Config().BuildClientOption()

	if authOpt.SelectDB != 0 || cacheOpt.SelectDB != 1 {
		t.Fatalf("expected isolated DBs 0 and 1, got %d and %d", authOpt.SelectDB, cacheOpt.SelectDB)
	}
	if !authOpt.DisableCache || authOpt.Dialer.Timeout != 3*time.Second {
		t.Fatalf("unexpected auth client option: %+v", authOpt)
	}
	if authVK.Name() == cacheVK.Name() {
		t.Fatal("multi-instance names must be isolated")
	}
}

func TestValkeyLifecycleHealthCheckAndPingFailure(t *testing.T) {
	st, err := New(nil, WithAddrs("10.0.0.30:6379"), WithPassword("secret"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	if err := st.HealthCheck(context.Background()); err == nil {
		t.Fatal("expected health check error before Start")
	}

	fh := &fakeValkeyHandle{}
	st.factory = func(vk.ClientOption) (clientHandle, vk.Client, error) {
		return fh, nil, nil
	}

	if err := st.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := st.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}
	if err := st.Stop(context.Background()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if err := st.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
	if fh.closed.Load() != 1 {
		t.Fatalf("expected Close called once, got %d", fh.closed.Load())
	}

	// 初始 Ping 失败必须立即关闭连接并返回错误
	fhFail := &fakeValkeyHandle{pingErr: errors.New("valkey down")}
	st.factory = func(vk.ClientOption) (clientHandle, vk.Client, error) {
		return fhFail, nil, nil
	}
	if err := st.Start(context.Background()); err == nil {
		t.Fatal("expected Start error on ping failure")
	}
	if fhFail.closed.Load() != 1 {
		t.Fatalf("expected Close on ping failure, got %d", fhFail.closed.Load())
	}
}
