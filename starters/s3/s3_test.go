package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	mc "github.com/minio/minio-go/v7"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/storage"
)

type fakeObjectClient struct {
	data map[string][]byte
}

func newFakeObjectClient() *fakeObjectClient {
	return &fakeObjectClient{data: make(map[string][]byte)}
}

func (f *fakeObjectClient) PutObject(_ context.Context, bucket, key string, r io.Reader, _ int64, _ mc.PutObjectOptions) (mc.UploadInfo, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return mc.UploadInfo{}, err
	}
	f.data[bucket+"/"+key] = raw
	return mc.UploadInfo{
		Bucket:       bucket,
		Key:          key,
		Size:         int64(len(raw)),
		ETag:         "etag-rustfs",
		LastModified: time.Now().UTC(),
	}, nil
}

func (f *fakeObjectClient) GetObject(_ context.Context, bucket, key string, _ mc.GetObjectOptions) (io.ReadCloser, mc.ObjectInfo, error) {
	raw, ok := f.data[bucket+"/"+key]
	if !ok {
		return nil, mc.ObjectInfo{}, mc.ErrorResponse{Code: "NoSuchKey", StatusCode: http.StatusNotFound}
	}
	return io.NopCloser(bytes.NewReader(raw)), mc.ObjectInfo{Key: key, Size: int64(len(raw))}, nil
}

func (f *fakeObjectClient) RemoveObject(_ context.Context, bucket, key string, _ mc.RemoveObjectOptions) error {
	delete(f.data, bucket+"/"+key)
	return nil
}

func (f *fakeObjectClient) StatObject(_ context.Context, bucket, key string, _ mc.StatObjectOptions) (mc.ObjectInfo, error) {
	raw, ok := f.data[bucket+"/"+key]
	if !ok {
		return mc.ObjectInfo{}, mc.ErrorResponse{Code: "NoSuchKey", StatusCode: http.StatusNotFound}
	}
	return mc.ObjectInfo{Key: key, Size: int64(len(raw)), ETag: "etag-rustfs"}, nil
}

func (f *fakeObjectClient) PresignedGetObject(_ context.Context, bucket, key string, _ time.Duration, _ url.Values) (*url.URL, error) {
	return url.Parse("http://rustfs.internal:9000/" + bucket + "/" + key + "?sig=get")
}

func (f *fakeObjectClient) PresignedPutObject(_ context.Context, bucket, key string, _ time.Duration) (*url.URL, error) {
	return url.Parse("http://rustfs.internal:9000/" + bucket + "/" + key + "?sig=put")
}

func (f *fakeObjectClient) ListBuckets(context.Context) ([]mc.BucketInfo, error) {
	return []mc.BucketInfo{{Name: "default"}}, nil
}

func TestS3FailFastForcePathStyleAndMultiInstance(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when endpoint/keys missing")
	}

	src := config.NewMemorySource("cfg", map[string]any{
		"s3": map[string]any{
			"rustfs": map[string]any{
				"endpoint":   "rustfs.internal:9000",
				"access_key": "rustfs-ak",
				"secret_key": "rustfs-sk",
			},
			"oss": map[string]any{
				"endpoint":         "oss-cn-hangzhou.aliyuncs.com",
				"access_key":       "oss-ak",
				"secret_key":       "oss-sk",
				"use_ssl":          true,
				"force_path_style": false,
			},
		},
	})

	rustfsSt, err := New(src.Sub("s3.rustfs"), WithInstanceName("s3-rustfs"))
	if err != nil {
		t.Fatalf("New rustfs failed: %v", err)
	}
	if !rustfsSt.Config().ForcePathStyle || rustfsSt.Config().BucketLookup() != mc.BucketLookupPath {
		t.Fatalf("expected default ForcePathStyle=true (BucketLookupPath) for RustFS, got %+v", rustfsSt.Config())
	}

	ossSt, err := New(src.Sub("s3.oss"), WithInstanceName("s3-oss"))
	if err != nil {
		t.Fatalf("New oss failed: %v", err)
	}
	if ossSt.Config().ForcePathStyle || ossSt.Config().BucketLookup() != mc.BucketLookupDNS {
		t.Fatalf("expected ForcePathStyle=false (BucketLookupDNS) for OSS, got %+v", ossSt.Config())
	}
}

func TestS3StoreOperationsAndErrorTranslation(t *testing.T) {
	st, err := New(nil, WithEndpoint("rustfs.internal:9000"), WithCredentials("ak", "sk"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ storage.Store = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	fake := newFakeObjectClient()
	st.factory = func(Config, http.RoundTripper) (objectClient, *mc.Client, error) {
		return fake, nil, nil
	}

	ctx := context.Background()
	if err := st.HealthCheck(ctx); err == nil {
		t.Fatal("expected error before Start")
	}
	if err := st.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := st.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}

	info, err := st.Put(ctx, "assets", "logo.txt", strings.NewReader("tenon-s3"), 8, &storage.PutOptions{
		ContentType: "text/plain",
	})
	if err != nil || info.Size != 8 {
		t.Fatalf("Put failed: info=%+v err=%v", info, err)
	}

	rc, gotInfo, err := st.Get(ctx, "assets", "logo.txt")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "tenon-s3" || gotInfo.Size != 8 {
		t.Fatalf("unexpected Get: body=%q info=%+v", string(body), gotInfo)
	}

	getURL, err := st.PresignGet(ctx, "assets", "logo.txt", 5*time.Minute)
	if err != nil || !strings.Contains(getURL, "sig=get") {
		t.Fatalf("unexpected PresignGet: %q err=%v", getURL, err)
	}
	putURL, err := st.PresignPut(ctx, "assets", "logo.txt", 5*time.Minute)
	if err != nil || !strings.Contains(putURL, "sig=put") {
		t.Fatalf("unexpected PresignPut: %q err=%v", putURL, err)
	}

	if err := st.Delete(ctx, "assets", "logo.txt"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := st.Stat(ctx, "assets", "logo.txt"); !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("expected ErrObjectNotFound, got %v", err)
	}
	if err := st.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}
