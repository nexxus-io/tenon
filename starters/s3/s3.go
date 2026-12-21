// Package s3 提供 Tenon 的通用 S3 协议对象存储 Starter（兼容 RustFS、MinIO、AWS S3、阿里云 OSS），
// 实现 storage.Store、tenon.Module 与 HealthChecker。
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	mc "github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/storage"
)

// Config 定义通用 S3 对象存储 Starter 的配置结构。
// 默认 ForcePathStyle=true，优先兼容 RustFS 与 MinIO；接入 AWS S3 / 阿里云 OSS 时可设为 false。
type Config struct {
	InstanceName   string        `json:"instance_name"`
	Endpoint       string        `json:"endpoint"`
	AccessKey      string        `json:"access_key"`
	SecretKey      string        `json:"secret_key"`
	SessionToken   string        `json:"session_token"`
	Region         string        `json:"region"`
	UseSSL         bool          `json:"use_ssl"`
	ForcePathStyle bool          `json:"force_path_style"`
	Timeout        time.Duration `json:"timeout"`
}

// DefaultConfig 返回 S3 Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName:   "s3",
		UseSSL:         false,
		ForcePathStyle: true,
		Timeout:        15 * time.Second,
	}
}

// Validate 执行 Fail-Fast 校验：Endpoint、AccessKey、SecretKey 缺失时立即报错，绝不静默回退 127.0.0.1。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("s3: instance_name cannot be empty")
	}
	if strings.TrimSpace(c.Endpoint) == "" {
		return errors.New("s3: endpoint is required")
	}
	if strings.TrimSpace(c.AccessKey) == "" {
		return errors.New("s3: access_key is required")
	}
	if strings.TrimSpace(c.SecretKey) == "" {
		return errors.New("s3: secret_key is required")
	}
	if c.Timeout <= 0 {
		return errors.New("s3: timeout must be positive")
	}
	return nil
}

// BucketLookup 返回映射到底层 S3 驱动的 Bucket 寻址模式（Path Style 或 Virtual-Hosted DNS Style）。
func (c Config) BucketLookup() mc.BucketLookupType {
	if c.ForcePathStyle {
		return mc.BucketLookupPath
	}
	return mc.BucketLookupDNS
}

// Option 定义 S3 Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithEndpoint(endpoint string) Option {
	return func(c *Config) { c.Endpoint = strings.TrimSpace(endpoint) }
}

func WithCredentials(accessKey, secretKey string) Option {
	return func(c *Config) {
		c.AccessKey = strings.TrimSpace(accessKey)
		c.SecretKey = secretKey
	}
}

func WithSessionToken(token string) Option {
	return func(c *Config) { c.SessionToken = token }
}

func WithRegion(region string) Option {
	return func(c *Config) { c.Region = strings.TrimSpace(region) }
}

func WithSSL(useSSL bool) Option {
	return func(c *Config) { c.UseSSL = useSSL }
}

func WithForcePathStyle(force bool) Option {
	return func(c *Config) { c.ForcePathStyle = force }
}

func WithTimeout(d time.Duration) Option {
	return func(c *Config) { c.Timeout = d }
}

type objectClient interface {
	PutObject(ctx context.Context, bucketName, objectName string, reader io.Reader, objectSize int64, opts mc.PutObjectOptions) (mc.UploadInfo, error)
	GetObject(ctx context.Context, bucketName, objectName string, opts mc.GetObjectOptions) (io.ReadCloser, mc.ObjectInfo, error)
	RemoveObject(ctx context.Context, bucketName, objectName string, opts mc.RemoveObjectOptions) error
	StatObject(ctx context.Context, bucketName, objectName string, opts mc.StatObjectOptions) (mc.ObjectInfo, error)
	PresignedGetObject(ctx context.Context, bucketName, objectName string, expires time.Duration, reqParams url.Values) (*url.URL, error)
	PresignedPutObject(ctx context.Context, bucketName, objectName string, expires time.Duration) (*url.URL, error)
	ListBuckets(ctx context.Context) ([]mc.BucketInfo, error)
}

type realObjectClient struct {
	raw *mc.Client
}

func (r realObjectClient) PutObject(ctx context.Context, bucketName, objectName string, reader io.Reader, objectSize int64, opts mc.PutObjectOptions) (mc.UploadInfo, error) {
	return r.raw.PutObject(ctx, bucketName, objectName, reader, objectSize, opts)
}

func (r realObjectClient) GetObject(ctx context.Context, bucketName, objectName string, opts mc.GetObjectOptions) (io.ReadCloser, mc.ObjectInfo, error) {
	obj, err := r.raw.GetObject(ctx, bucketName, objectName, opts)
	if err != nil {
		return nil, mc.ObjectInfo{}, err
	}
	info, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		return nil, mc.ObjectInfo{}, err
	}
	return obj, info, nil
}

func (r realObjectClient) RemoveObject(ctx context.Context, bucketName, objectName string, opts mc.RemoveObjectOptions) error {
	return r.raw.RemoveObject(ctx, bucketName, objectName, opts)
}

func (r realObjectClient) StatObject(ctx context.Context, bucketName, objectName string, opts mc.StatObjectOptions) (mc.ObjectInfo, error) {
	return r.raw.StatObject(ctx, bucketName, objectName, opts)
}

func (r realObjectClient) PresignedGetObject(ctx context.Context, bucketName, objectName string, expires time.Duration, reqParams url.Values) (*url.URL, error) {
	return r.raw.PresignedGetObject(ctx, bucketName, objectName, expires, reqParams)
}

func (r realObjectClient) PresignedPutObject(ctx context.Context, bucketName, objectName string, expires time.Duration) (*url.URL, error) {
	return r.raw.PresignedPutObject(ctx, bucketName, objectName, expires)
}

func (r realObjectClient) ListBuckets(ctx context.Context) ([]mc.BucketInfo, error) {
	return r.raw.ListBuckets(ctx)
}

type clientFactory func(cfg Config, rt http.RoundTripper) (objectClient, *mc.Client, error)

// Starter 是通用 S3 对象存储连接器，实现 storage.Store、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg       Config
	transport http.RoundTripper
	factory   clientFactory

	mu      sync.Mutex
	client  objectClient
	raw     *mc.Client
	started bool
}

// New 通过三层配置覆盖创建 S3 Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	return &Starter{
		cfg:     cfg,
		factory: defaultClientFactory,
	}, nil
}

// SetTransport 设置自定义 http.RoundTripper。
func (s *Starter) SetTransport(rt http.RoundTripper) {
	s.mu.Lock()
	s.transport = rt
	s.mu.Unlock()
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	return s.cfg
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Client 返回底层 *minio.Client（仅在 Start 成功后非 nil）。
func (s *Starter) Client() *mc.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw
}

// Init 校验配置合法性。
func (s *Starter) Init(context.Context) error {
	return s.cfg.Validate()
}

// Start 初始化 S3 客户端并执行连通性探测。
func (s *Starter) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("s3: starter already started")
	}
	rt := s.transport
	factory := s.factory
	s.mu.Unlock()

	client, raw, err := factory(s.cfg, rt)
	if err != nil {
		return fmt.Errorf("s3: create client failed: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if _, err := client.ListBuckets(pingCtx); err != nil {
		return fmt.Errorf("s3: initial ping failed: %w", err)
	}

	s.mu.Lock()
	s.client = client
	s.raw = raw
	s.started = true
	s.mu.Unlock()
	return nil
}

// Stop 幂等停止 S3 Starter。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	s.started = false
	s.client = nil
	s.raw = nil
	s.mu.Unlock()
	return nil
}

// HealthCheck 实现 tenon.HealthChecker 接口。
func (s *Starter) HealthCheck(ctx context.Context) error {
	return s.Ping(ctx)
}

// Ping 探测对象存储服务连通性。
func (s *Starter) Ping(ctx context.Context) error {
	client, err := s.requireClient()
	if err != nil {
		return err
	}
	if _, err := client.ListBuckets(ctx); err != nil {
		return fmt.Errorf("s3: ping failed: %w", err)
	}
	return nil
}

// Put 上传对象。
func (s *Starter) Put(ctx context.Context, bucket, key string, r io.Reader, size int64, opts *storage.PutOptions) (*storage.ObjectInfo, error) {
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return nil, errors.New("s3: bucket and key cannot be empty")
	}
	if r == nil {
		return nil, errors.New("s3: reader cannot be nil")
	}
	client, err := s.requireClient()
	if err != nil {
		return nil, err
	}

	mcOpts := mc.PutObjectOptions{}
	if opts != nil {
		mcOpts.ContentType = opts.ContentType
		mcOpts.UserMetadata = opts.Metadata
	}

	info, err := client.PutObject(ctx, bucket, key, r, size, mcOpts)
	if err != nil {
		return nil, fmt.Errorf("s3: put object %s/%s failed: %w", bucket, key, err)
	}
	return &storage.ObjectInfo{
		Bucket:       info.Bucket,
		Key:          info.Key,
		Size:         info.Size,
		ETag:         info.ETag,
		LastModified: info.LastModified,
		ContentType:  mcOpts.ContentType,
		Metadata:     mcOpts.UserMetadata,
	}, nil
}

// Get 获取对象内容与元数据。
func (s *Starter) Get(ctx context.Context, bucket, key string) (io.ReadCloser, *storage.ObjectInfo, error) {
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return nil, nil, errors.New("s3: bucket and key cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return nil, nil, err
	}

	rc, info, err := client.GetObject(ctx, bucket, key, mc.GetObjectOptions{})
	if err != nil {
		return nil, nil, translateError(err)
	}
	return rc, toObjectInfo(bucket, info), nil
}

// Delete 删除对象。
func (s *Starter) Delete(ctx context.Context, bucket, key string) error {
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return errors.New("s3: bucket and key cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return err
	}
	if err := client.RemoveObject(ctx, bucket, key, mc.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("s3: delete object %s/%s failed: %w", bucket, key, err)
	}
	return nil
}

// Stat 查询对象元数据。
func (s *Starter) Stat(ctx context.Context, bucket, key string) (*storage.ObjectInfo, error) {
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return nil, errors.New("s3: bucket and key cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return nil, err
	}
	info, err := client.StatObject(ctx, bucket, key, mc.StatObjectOptions{})
	if err != nil {
		return nil, translateError(err)
	}
	return toObjectInfo(bucket, info), nil
}

// PresignGet 生成预签名下载链接。
func (s *Starter) PresignGet(ctx context.Context, bucket, key string, expires time.Duration) (string, error) {
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return "", errors.New("s3: bucket and key cannot be empty")
	}
	if expires <= 0 {
		return "", errors.New("s3: presign expires must be positive")
	}
	client, err := s.requireClient()
	if err != nil {
		return "", err
	}
	u, err := client.PresignedGetObject(ctx, bucket, key, expires, nil)
	if err != nil {
		return "", fmt.Errorf("s3: presign get failed: %w", err)
	}
	return u.String(), nil
}

// PresignPut 生成预签名上传链接。
func (s *Starter) PresignPut(ctx context.Context, bucket, key string, expires time.Duration) (string, error) {
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return "", errors.New("s3: bucket and key cannot be empty")
	}
	if expires <= 0 {
		return "", errors.New("s3: presign expires must be positive")
	}
	client, err := s.requireClient()
	if err != nil {
		return "", err
	}
	u, err := client.PresignedPutObject(ctx, bucket, key, expires)
	if err != nil {
		return "", fmt.Errorf("s3: presign put failed: %w", err)
	}
	return u.String(), nil
}

func (s *Starter) requireClient() (objectClient, error) {
	s.mu.Lock()
	client := s.client
	started := s.started
	s.mu.Unlock()
	if !started || client == nil {
		return nil, errors.New("s3: starter not started")
	}
	return client, nil
}

func defaultClientFactory(cfg Config, rt http.RoundTripper) (objectClient, *mc.Client, error) {
	client, err := mc.New(cfg.Endpoint, &mc.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, cfg.SessionToken),
		Secure:       cfg.UseSSL,
		Region:       cfg.Region,
		BucketLookup: cfg.BucketLookup(),
		Transport:    rt,
	})
	if err != nil {
		return nil, nil, err
	}
	return realObjectClient{raw: client}, client, nil
}

func toObjectInfo(bucket string, info mc.ObjectInfo) *storage.ObjectInfo {
	return &storage.ObjectInfo{
		Bucket:       bucket,
		Key:          info.Key,
		Size:         info.Size,
		ContentType:  info.ContentType,
		ETag:         info.ETag,
		LastModified: info.LastModified,
		Metadata:     info.UserMetadata,
	}
}

func translateError(err error) error {
	resp := mc.ToErrorResponse(err)
	if resp.Code == "NoSuchKey" || resp.Code == "NoSuchObject" || resp.StatusCode == http.StatusNotFound {
		return storage.ErrObjectNotFound
	}
	return err
}
