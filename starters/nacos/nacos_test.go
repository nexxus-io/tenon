package nacos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nacos-group/nacos-sdk-go/v2/vo"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
)

type fakeNacosClient struct {
	mu           sync.Mutex
	content      string
	getErr       error
	listenErr    error
	onChange     func(namespace, group, dataId, data string)
	cancelCalled bool
	closed       bool
}

func (f *fakeNacosClient) GetConfig(vo.ConfigParam) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return "", f.getErr
	}
	return f.content, nil
}

func (f *fakeNacosClient) ListenConfig(params vo.ConfigParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listenErr != nil {
		return f.listenErr
	}
	f.onChange = params.OnChange
	return nil
}

func (f *fakeNacosClient) CancelListenConfig(vo.ConfigParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelCalled = true
	return nil
}

func (f *fakeNacosClient) CloseClient() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func (f *fakeNacosClient) push(newContent string) {
	f.mu.Lock()
	f.content = newContent
	cb := f.onChange
	f.mu.Unlock()
	if cb != nil {
		cb("", "DEFAULT_GROUP", "app.yaml", newContent)
	}
}

func TestNacosDefaultPathsAndFailFast(t *testing.T) {
	def := DefaultConfig()
	if !strings.HasPrefix(def.LogDir, os.TempDir()) || !strings.HasPrefix(def.CacheDir, os.TempDir()) {
		t.Fatalf("expected LogDir/CacheDir under system temp dir, got log=%q cache=%q", def.LogDir, def.CacheDir)
	}
	if def.CacheDir != filepath.Join(os.TempDir(), "tenon-nacos", "cache") {
		t.Fatalf("unexpected default CacheDir: %q", def.CacheDir)
	}

	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when server_addrs and data_id are missing")
	}
	if _, err := New(nil, WithServerAddrs("10.0.0.1:8848")); err == nil {
		t.Fatal("expected fail-fast error when data_id is missing")
	}
	if _, err := New(nil, WithServerAddrs("invalid-addr"), WithDataID("app.yaml")); err == nil {
		t.Fatal("expected fail-fast error for invalid server addr")
	}
}

func TestNacosLifecycleYAMLSubAndHotReload(t *testing.T) {
	ext := config.NewMemorySource("bootstrap", map[string]any{
		"server_addrs": []string{"10.0.0.1:8848"},
		"data_id":      "app.yaml",
		"group":        "APP_GROUP",
	})

	// 验证三层覆盖：defaults < ext < functional options
	st, err := New(ext, WithInstanceName("nacos-primary"), WithGroup("OVERRIDE_GROUP"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if st.Name() != "nacos-primary" || st.Config().Group != "OVERRIDE_GROUP" {
		t.Fatalf("unexpected config: %+v", st.Config())
	}

	// 验证接口契约：config.ConfigSource + tenon.Module + tenon.HealthChecker
	var _ config.ConfigSource = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	fake := &fakeNacosClient{
		content: "valkey:\n  auth:\n    host: 10.0.0.10\n    db: 0\n",
	}
	st.factory = func(Config) (configClient, error) { return fake, nil }

	// 未启动时 HealthCheck 必须报错
	if err := st.HealthCheck(context.Background()); err == nil {
		t.Fatal("expected health check error before Start")
	}

	if err := st.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := st.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	type vkCfg struct {
		Host string `json:"host"`
		DB   int    `json:"db"`
	}
	got, err := config.Bind(vkCfg{}, st.Sub("valkey.auth"))
	if err != nil {
		t.Fatalf("Bind from nacos Sub failed: %v", err)
	}
	if got.Host != "10.0.0.10" || got.DB != 0 {
		t.Fatalf("unexpected decoded sub config: %+v", got)
	}

	// 验证热更新穿透 Sub()
	var updatedHost atomic.Value
	cancel, err := st.Sub("valkey.auth").Watch(context.Background(), func(src config.ConfigSource) {
		cfg, bindErr := config.Bind(vkCfg{}, src)
		if bindErr == nil {
			updatedHost.Store(cfg.Host)
		}
	})
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}
	defer cancel()

	fake.push("valkey:\n  auth:\n    host: 10.0.0.99\n    db: 0\n")
	if v, _ := updatedHost.Load().(string); v != "10.0.0.99" {
		t.Fatalf("expected hot reload host 10.0.0.99, got %q", v)
	}

	// 优雅停机与幂等校验
	if err := st.Stop(context.Background()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if err := st.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
	if !fake.cancelCalled || !fake.closed {
		t.Fatalf("expected cancel listen and close client on Stop, got cancel=%v closed=%v", fake.cancelCalled, fake.closed)
	}
}

func TestNacosStartFailureClosesClient(t *testing.T) {
	st, err := New(nil, WithServerAddrs("10.0.0.1:8848"), WithDataID("app.yaml"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	fake := &fakeNacosClient{getErr: errors.New("nacos unreachable")}
	st.factory = func(Config) (configClient, error) { return fake, nil }

	if err := st.Start(context.Background()); err == nil {
		t.Fatal("expected Start error when GetConfig fails")
	}
	if !fake.closed {
		t.Fatal("expected client to be closed when initial GetConfig fails")
	}
}
