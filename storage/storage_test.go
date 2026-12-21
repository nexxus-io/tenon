package storage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestMemoryStoreCRUDAndPresign(t *testing.T) {
	var store Store = NewMemoryStore()
	ctx := context.Background()

	info, err := store.Put(ctx, "avatars", "u1.txt", strings.NewReader("hello tenon"), -1, &PutOptions{
		ContentType: "text/plain",
		Metadata:    map[string]string{"owner": "u1"},
	})
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if info.Size != 11 || info.ETag == "" || info.Metadata["owner"] != "u1" {
		t.Fatalf("unexpected put info: %+v", info)
	}

	rc, gotInfo, err := store.Get(ctx, "avatars", "u1.txt")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	raw, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(raw) != "hello tenon" || gotInfo.ContentType != "text/plain" {
		t.Fatalf("unexpected get result: data=%q info=%+v err=%v", string(raw), gotInfo, err)
	}

	stat, err := store.Stat(ctx, "avatars", "u1.txt")
	if err != nil || stat.Size != 11 {
		t.Fatalf("unexpected stat: %+v err=%v", stat, err)
	}

	getURL, err := store.PresignGet(ctx, "avatars", "u1.txt", 5*time.Minute)
	if err != nil || !strings.Contains(getURL, "avatars/u1.txt") {
		t.Fatalf("unexpected presign get: %q err=%v", getURL, err)
	}
	putURL, err := store.PresignPut(ctx, "avatars", "u1.txt", 5*time.Minute)
	if err != nil || !strings.Contains(putURL, "avatars/u1.txt") {
		t.Fatalf("unexpected presign put: %q err=%v", putURL, err)
	}

	if err := store.Delete(ctx, "avatars", "u1.txt"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := store.Stat(ctx, "avatars", "u1.txt"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("expected ErrObjectNotFound after delete, got %v", err)
	}
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
}
