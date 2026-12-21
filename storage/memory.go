package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"
	"time"
)

type memoryObject struct {
	data []byte
	info ObjectInfo
}

// MemoryStore 是基于内存的并发安全对象存储实现，便于业务模块无外部依赖开展单元测试。
type MemoryStore struct {
	mu      sync.RWMutex
	objects map[string]memoryObject
}

// NewMemoryStore 创建内存对象存储实例。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		objects: make(map[string]memoryObject),
	}
}

func objectPath(bucket, key string) (string, error) {
	b := strings.TrimSpace(bucket)
	k := strings.TrimSpace(key)
	if b == "" || k == "" {
		return "", errors.New("storage: bucket and key cannot be empty")
	}
	return b + "/" + k, nil
}

// Put 写入对象数据并计算校验 ETag。
func (m *MemoryStore) Put(_ context.Context, bucket, key string, r io.Reader, _ int64, opts *PutOptions) (*ObjectInfo, error) {
	id, err := objectPath(bucket, key)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New("storage: reader cannot be nil")
	}

	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("storage: read object failed: %w", err)
	}

	sum := sha256.Sum256(data)
	info := ObjectInfo{
		Bucket:       strings.TrimSpace(bucket),
		Key:          strings.TrimSpace(key),
		Size:         int64(len(data)),
		ETag:         hex.EncodeToString(sum[:]),
		LastModified: time.Now().UTC(),
	}
	if opts != nil {
		info.ContentType = opts.ContentType
		if len(opts.Metadata) > 0 {
			info.Metadata = maps.Clone(opts.Metadata)
		}
	}

	m.mu.Lock()
	m.objects[id] = memoryObject{
		data: data,
		info: info,
	}
	m.mu.Unlock()

	cp := cloneObjectInfo(info)
	return &cp, nil
}

// Get 读取对象数据与元数据。
func (m *MemoryStore) Get(_ context.Context, bucket, key string) (io.ReadCloser, *ObjectInfo, error) {
	id, err := objectPath(bucket, key)
	if err != nil {
		return nil, nil, err
	}

	m.mu.RLock()
	obj, ok := m.objects[id]
	m.mu.RUnlock()
	if !ok {
		return nil, nil, ErrObjectNotFound
	}

	buf := make([]byte, len(obj.data))
	copy(buf, obj.data)
	cp := cloneObjectInfo(obj.info)
	return io.NopCloser(bytes.NewReader(buf)), &cp, nil
}

// Delete 删除指定对象（不存在时幂等返回 nil）。
func (m *MemoryStore) Delete(_ context.Context, bucket, key string) error {
	id, err := objectPath(bucket, key)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.objects, id)
	m.mu.Unlock()
	return nil
}

// Stat 查询对象元数据。
func (m *MemoryStore) Stat(_ context.Context, bucket, key string) (*ObjectInfo, error) {
	id, err := objectPath(bucket, key)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	obj, ok := m.objects[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrObjectNotFound
	}
	cp := cloneObjectInfo(obj.info)
	return &cp, nil
}

// PresignGet 生成用于单测验证的模拟预签名下载链接。
func (m *MemoryStore) PresignGet(_ context.Context, bucket, key string, expires time.Duration) (string, error) {
	id, err := objectPath(bucket, key)
	if err != nil {
		return "", err
	}
	if expires <= 0 {
		return "", errors.New("storage: presign expires must be positive")
	}
	return fmt.Sprintf("memory://get/%s?expires=%d", id, int64(expires.Seconds())), nil
}

// PresignPut 生成用于单测验证的模拟预签名上传链接。
func (m *MemoryStore) PresignPut(_ context.Context, bucket, key string, expires time.Duration) (string, error) {
	id, err := objectPath(bucket, key)
	if err != nil {
		return "", err
	}
	if expires <= 0 {
		return "", errors.New("storage: presign expires must be positive")
	}
	return fmt.Sprintf("memory://put/%s?expires=%d", id, int64(expires.Seconds())), nil
}

// Ping 返回存储可用状态。
func (m *MemoryStore) Ping(context.Context) error {
	return nil
}

func cloneObjectInfo(info ObjectInfo) ObjectInfo {
	cp := info
	if len(info.Metadata) > 0 {
		cp.Metadata = maps.Clone(info.Metadata)
	}
	return cp
}
