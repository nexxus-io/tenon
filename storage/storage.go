package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrObjectNotFound 表示目标对象不存在。
var ErrObjectNotFound = errors.New("storage: object not found")

// ObjectInfo 描述对象元数据。
type ObjectInfo struct {
	Bucket       string            `json:"bucket"`
	Key          string            `json:"key"`
	Size         int64             `json:"size"`
	ContentType  string            `json:"content_type,omitempty"`
	ETag         string            `json:"etag,omitempty"`
	LastModified time.Time         `json:"last_modified"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

// PutOptions 定义上传对象时的可选参数。
type PutOptions struct {
	ContentType string
	Metadata    map[string]string
}

// Store 定义对象与文件存储 SPI（由 starters/s3 等实现）。
type Store interface {
	Put(ctx context.Context, bucket, key string, r io.Reader, size int64, opts *PutOptions) (*ObjectInfo, error)
	Get(ctx context.Context, bucket, key string) (io.ReadCloser, *ObjectInfo, error)
	Delete(ctx context.Context, bucket, key string) error
	Stat(ctx context.Context, bucket, key string) (*ObjectInfo, error)
	PresignGet(ctx context.Context, bucket, key string, expires time.Duration) (string, error)
	PresignPut(ctx context.Context, bucket, key string, expires time.Duration) (string, error)
	Ping(ctx context.Context) error
}
