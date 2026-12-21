package postgres

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
)

type fakePool struct {
	pingErr error
	closed  atomic.Int32
}

func (f *fakePool) Ping(context.Context) error { return f.pingErr }
func (f *fakePool) Close()                     { f.closed.Add(1) }

func TestPostgresFailFastValidation(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when host/dsn missing")
	}
	// DSN 缺少显式主机时绝不静默回退
	if _, err := New(nil, WithDSN("postgres:///mydb")); err == nil {
		t.Fatal("expected fail-fast error when dsn has no explicit host")
	}
	// 默认密码必填
	if _, err := New(nil, WithHost("10.0.0.10", 5432), WithCredentials("app", "", "tenon")); err == nil {
		t.Fatal("expected fail-fast error when password is empty")
	}
	// 显式允许空密码时可通过
	if _, err := New(nil, WithHost("10.0.0.10", 5432), WithCredentials("app", "", "tenon"), WithAllowEmptyPassword(true)); err != nil {
		t.Fatalf("unexpected error with AllowEmptyPassword: %v", err)
	}
}

func TestPostgresThreeLayerBindAndPoolConfig(t *testing.T) {
	src := config.NewMemorySource("cfg", map[string]any{
		"postgres": map[string]any{
			"primary": map[string]any{
				"host":              "10.0.0.20",
				"user":              "tenon",
				"password":          "secret",
				"database":          "tenon_core",
				"max_conns":         40,
				"max_conn_lifetime": "45m",
			},
			"analytics": map[string]any{
				"dsn": "postgres://ro:ro_pass@10.0.0.21:5433/tenon_bi?sslmode=require",
			},
		},
	})

	primary, err := New(
		src.Sub("postgres.primary"),
		WithInstanceName("postgres-primary"),
		WithPoolSize(4, 50),
		WithConnectTimeout(3*time.Second),
	)
	if err != nil {
		t.Fatalf("New primary failed: %v", err)
	}
	analytics, err := New(
		src.Sub("postgres.analytics"),
		WithInstanceName("postgres-analytics"),
	)
	if err != nil {
		t.Fatalf("New analytics failed: %v", err)
	}

	if primary.Name() == analytics.Name() {
		t.Fatal("multi-instance names must be isolated")
	}

	poolCfg, err := primary.Config().BuildPoolConfig()
	if err != nil {
		t.Fatalf("BuildPoolConfig primary failed: %v", err)
	}
	if poolCfg.ConnConfig.Host != "10.0.0.20" || poolCfg.ConnConfig.Port != 5432 || poolCfg.MaxConns != 50 || poolCfg.MinConns != 4 {
		t.Fatalf("unexpected primary poolCfg: host=%s port=%d max=%d min=%d", poolCfg.ConnConfig.Host, poolCfg.ConnConfig.Port, poolCfg.MaxConns, poolCfg.MinConns)
	}

	biCfg, err := analytics.Config().BuildPoolConfig()
	if err != nil {
		t.Fatalf("BuildPoolConfig analytics failed: %v", err)
	}
	if biCfg.ConnConfig.Host != "10.0.0.21" || biCfg.ConnConfig.Port != 5433 || biCfg.ConnConfig.Database != "tenon_bi" {
		t.Fatalf("unexpected analytics poolCfg: host=%s port=%d db=%s", biCfg.ConnConfig.Host, biCfg.ConnConfig.Port, biCfg.ConnConfig.Database)
	}
}

func TestPostgresLifecycleHealthCheckAndRollback(t *testing.T) {
	st, err := New(nil, WithHost("10.0.0.20", 5432), WithCredentials("tenon", "secret", "tenon_db"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	// 未启动时 HealthCheck 必须失败
	if err := st.HealthCheck(context.Background()); err == nil {
		t.Fatal("expected error before Start")
	}

	fp := &fakePool{}
	st.factory = func(context.Context, *pgxpool.Config) (poolHandle, *pgxpool.Pool, error) {
		return fp, nil, nil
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
	if fp.closed.Load() != 1 {
		t.Fatalf("expected Close called exactly once, got %d", fp.closed.Load())
	}

	// 验证初始 Ping 失败时自动释放连接池
	fpFail := &fakePool{pingErr: errors.New("connection refused")}
	st.factory = func(context.Context, *pgxpool.Config) (poolHandle, *pgxpool.Pool, error) {
		return fpFail, nil, nil
	}
	if err := st.Start(context.Background()); err == nil {
		t.Fatal("expected Start error when initial ping fails")
	}
	if fpFail.closed.Load() != 1 {
		t.Fatalf("expected pool closed on ping failure, got %d", fpFail.closed.Load())
	}
}
