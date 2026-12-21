package yamlconfig

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
)

func TestYAMLConfigFailFast(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when file_path missing")
	}
	st, err := New(nil, WithFilePath(filepath.Join(t.TempDir(), "nonexistent.yaml")))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if err := st.Start(context.Background()); err == nil {
		t.Fatal("expected Start error for nonexistent file")
	}
}

func TestYAMLConfigSubBindAndHotReload(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "app.yaml")
	if err := os.WriteFile(cfgFile, []byte("postgres:\n  primary:\n    host: 10.0.0.1\n    port: 5432\n"), 0o600); err != nil {
		t.Fatalf("write temp yaml failed: %v", err)
	}

	st, err := New(nil,
		WithInstanceName("local-yaml"),
		WithFilePath(cfgFile),
		WithWatchInterval(30*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ config.ConfigSource = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	ctx := context.Background()
	if err := st.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = st.Stop(ctx) }()

	if err := st.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	type pgCfg struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	got, err := config.Bind(pgCfg{Port: 5432}, st.Sub("postgres.primary"))
	if err != nil || got.Host != "10.0.0.1" {
		t.Fatalf("unexpected bound config: %+v err=%v", got, err)
	}

	var latestHost atomic.Value
	cancel, err := st.Sub("postgres.primary").Watch(ctx, func(updated config.ConfigSource) {
		c, bindErr := config.Bind(pgCfg{}, updated)
		if bindErr == nil {
			latestHost.Store(c.Host)
		}
	})
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}
	defer cancel()

	// 修改文件内容，验证后台轮询自动触发 Sub() 热更新
	if err := os.WriteFile(cfgFile, []byte("postgres:\n  primary:\n    host: 10.0.0.99\n    port: 5432\n"), 0o600); err != nil {
		t.Fatalf("update temp yaml failed: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := latestHost.Load().(string); v == "10.0.0.99" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if v, _ := latestHost.Load().(string); v != "10.0.0.99" {
		t.Fatalf("expected hot reload host 10.0.0.99, got %q", v)
	}
}
