package config

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

type valkeyCfg struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	DB       int    `json:"db"`
	PoolSize int    `json:"pool_size"`
}

func (c valkeyCfg) Validate() error {
	if c.Host == "" {
		return errors.New("host is required")
	}
	if c.Port <= 0 {
		return errors.New("port must be positive")
	}
	return nil
}

func TestBindThreeLayerOverrideAndMultiInstanceSub(t *testing.T) {
	raw := []byte(`{
		"valkey": {
			"auth": {
				"host": "10.0.0.10",
				"db": 0
			},
			"cache": {
				"host": "10.0.0.11",
				"db": 1,
				"pool_size": 32
			}
		}
	}`)

	src, err := NewJSONSource("nacos-mock", raw)
	if err != nil {
		t.Fatalf("NewJSONSource failed: %v", err)
	}

	defaults := valkeyCfg{
		Port:     6379,
		PoolSize: 16,
	}

	// 验证三层覆盖：defaults < external(Sub) < code option
	authCfg, err := Bind(
		defaults,
		src.Sub("valkey.auth"),
		func(c *valkeyCfg) { c.PoolSize = 64 },
	)
	if err != nil {
		t.Fatalf("Bind auth failed: %v", err)
	}
	if authCfg.Host != "10.0.0.10" || authCfg.Port != 6379 || authCfg.DB != 0 || authCfg.PoolSize != 64 {
		t.Fatalf("unexpected authCfg: %+v", authCfg)
	}

	// 验证同一 Starter 多实例隔离
	cacheCfg, err := Bind(defaults, src.Sub("valkey.cache"))
	if err != nil {
		t.Fatalf("Bind cache failed: %v", err)
	}
	if cacheCfg.Host != "10.0.0.11" || cacheCfg.DB != 1 || cacheCfg.PoolSize != 32 {
		t.Fatalf("unexpected cacheCfg: %+v", cacheCfg)
	}
}

func TestBindFailFastValidation(t *testing.T) {
	defaults := valkeyCfg{Port: 6379}
	_, err := Bind(defaults, EmptySource())
	if err == nil {
		t.Fatal("expected fail-fast validation error when host is missing")
	}
}

func TestMemorySourceSubWatchAndCancel(t *testing.T) {
	src := NewMemorySource("mem", map[string]any{
		"valkey": map[string]any{
			"auth": map[string]any{"host": "10.0.0.1", "port": 6379},
		},
	})

	sub := src.Sub("valkey.auth")
	var called atomic.Int32
	var latestHost string

	cancel, err := sub.Watch(context.Background(), func(updated ConfigSource) {
		called.Add(1)
		cfg, bindErr := Bind(valkeyCfg{Port: 6379}, updated)
		if bindErr == nil {
			latestHost = cfg.Host
		}
	})
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}

	src.Update(map[string]any{
		"valkey": map[string]any{
			"auth": map[string]any{"host": "10.0.0.2", "port": 6379},
		},
	})
	if called.Load() != 1 || latestHost != "10.0.0.2" {
		t.Fatalf("expected watch callback once with host 10.0.0.2, got count=%d host=%q", called.Load(), latestHost)
	}

	cancel()
	src.Update(map[string]any{
		"valkey": map[string]any{
			"auth": map[string]any{"host": "10.0.0.3", "port": 6379},
		},
	})
	if called.Load() != 1 {
		t.Fatalf("expected no callback after cancel, got count=%d", called.Load())
	}
}
