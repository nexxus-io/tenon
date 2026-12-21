package config

import (
	"reflect"
	"testing"
	"time"
)

func TestDurationJSONAndBind(t *testing.T) {
	type sampleCfg struct {
		Timeout Duration `json:"timeout"`
		Idle    Duration `json:"idle"`
		Zero    Duration `json:"zero"`
	}

	src, err := NewJSONSource("dur-test", []byte(`{
		"timeout": "15s",
		"idle": 3000000000,
		"zero": ""
	}`))
	if err != nil {
		t.Fatalf("NewJSONSource failed: %v", err)
	}

	got, err := Bind(sampleCfg{Timeout: Duration(5 * time.Second)}, src)
	if err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if got.Timeout.Std() != 15*time.Second {
		t.Fatalf("expected 15s, got %v", got.Timeout.Std())
	}
	if got.Idle.Std() != 3*time.Second {
		t.Fatalf("expected 3s from integer ns, got %v", got.Idle.Std())
	}
	if got.Zero.Std() != 0 {
		t.Fatalf("expected 0 for empty string, got %v", got.Zero.Std())
	}

	// 非法时长字符串应报错
	badSrc, _ := NewJSONSource("bad", []byte(`{"timeout": "not-a-duration"}`))
	if _, err := Bind(sampleCfg{}, badSrc); err == nil {
		t.Fatal("expected error for invalid duration string")
	}
}

func TestSubKeys(t *testing.T) {
	src, err := NewJSONSource("subkeys-test", []byte(`{
		"valkey": {
			"cache": {"db": 1},
			"auth": {"db": 0},
			"queue": {"db": 2}
		},
		"scalar": "hello"
	}`))
	if err != nil {
		t.Fatalf("NewJSONSource failed: %v", err)
	}

	// 1. 正常返回排序后的直属子节点键名
	keys, err := SubKeys(src, "valkey")
	if err != nil {
		t.Fatalf("SubKeys(valkey) failed: %v", err)
	}
	want := []string{"auth", "cache", "queue"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("SubKeys mismatch: got %v want %v", keys, want)
	}

	// 2. 缺失 section 返回空切片且无错误
	missing, err := SubKeys(src, "not.exist")
	if err != nil || len(missing) != 0 {
		t.Fatalf("expected empty slice and nil err for missing section, got %v err=%v", missing, err)
	}

	// 3. nil 配置源或 EmptySource 返回空切片且无错误
	if empty, err := SubKeys(nil, "valkey"); err != nil || len(empty) != 0 {
		t.Fatalf("expected empty slice for nil source, got %v err=%v", empty, err)
	}
	if empty, err := SubKeys(EmptySource(), "valkey"); err != nil || len(empty) != 0 {
		t.Fatalf("expected empty slice for EmptySource, got %v err=%v", empty, err)
	}

	// 4. 非 object 节点返回错误
	if _, err := SubKeys(src, "scalar"); err == nil {
		t.Fatal("expected error when section is not an object")
	}
}
