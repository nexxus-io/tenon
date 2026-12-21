// Package opensearch 提供 Tenon 的 OpenSearch Starter，实现 search.Engine、tenon.Module 与 HealthChecker。
package opensearch

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	osgo "github.com/opensearch-project/opensearch-go/v4"

	"github.com/nexxus-io/tenon/config"
	"github.com/nexxus-io/tenon/search"
)

// Config 定义 OpenSearch Starter 的配置结构。
type Config struct {
	InstanceName       string        `json:"instance_name"`
	Addresses          []string      `json:"addresses"`
	Username           string        `json:"username"`
	Password           string        `json:"password"`
	Timeout            time.Duration `json:"timeout"`
	MaxRetries         int           `json:"max_retries"`
	InsecureSkipVerify bool          `json:"insecure_skip_verify"`
}

// DefaultConfig 返回 OpenSearch Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName: "opensearch",
		Timeout:      10 * time.Second,
		MaxRetries:   2,
	}
}

// Validate 执行 Fail-Fast 校验：Addresses 必填且必须为有效地址，绝不静默回退 127.0.0.1。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("opensearch: instance_name cannot be empty")
	}
	if len(c.Addresses) == 0 {
		return errors.New("opensearch: addresses is required")
	}
	for _, raw := range c.Addresses {
		addr := strings.TrimSpace(raw)
		if addr == "" {
			return errors.New("opensearch: address item cannot be empty")
		}
		u, err := url.Parse(addr)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
			return fmt.Errorf("opensearch: invalid address %q (expected http(s)://host:port)", raw)
		}
	}
	if c.Timeout <= 0 {
		return errors.New("opensearch: timeout must be positive")
	}
	if c.MaxRetries < 0 {
		return errors.New("opensearch: max_retries cannot be negative")
	}
	return nil
}

// Option 定义 OpenSearch Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithAddresses(addrs ...string) Option {
	return func(c *Config) { c.Addresses = append([]string(nil), addrs...) }
}

func WithAuth(username, password string) Option {
	return func(c *Config) {
		c.Username = username
		c.Password = password
	}
}

func WithTimeout(d time.Duration) Option {
	return func(c *Config) { c.Timeout = d }
}

func WithMaxRetries(n int) Option {
	return func(c *Config) { c.MaxRetries = n }
}

func WithInsecureSkipVerify(skip bool) Option {
	return func(c *Config) { c.InsecureSkipVerify = skip }
}

// Starter 是 OpenSearch 连接器，实现 search.Engine、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg       Config
	transport http.RoundTripper

	mu      sync.Mutex
	client  *osgo.Client
	started bool
}

// New 通过三层配置覆盖创建 OpenSearch Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	return &Starter{
		cfg: cfg,
	}, nil
}

// SetTransport 设置自定义 http.RoundTripper（用于自定义 TLS、链路追踪或离线单元测试）。
func (s *Starter) SetTransport(rt http.RoundTripper) {
	s.mu.Lock()
	s.transport = rt
	s.mu.Unlock()
}

// Config 返回生效后的只读配置副本。
func (s *Starter) Config() Config {
	cp := s.cfg
	cp.Addresses = append([]string(nil), s.cfg.Addresses...)
	return cp
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Client 返回底层 *opensearch.Client（仅在 Start 成功后非 nil）。
func (s *Starter) Client() *osgo.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// Init 校验配置合法性。
func (s *Starter) Init(context.Context) error {
	return s.cfg.Validate()
}

// Start 初始化 OpenSearch 客户端并执行连通性 Ping 探测。
func (s *Starter) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("opensearch: starter already started")
	}
	rt := s.transport
	s.mu.Unlock()

	if rt == nil {
		rt = &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: s.cfg.InsecureSkipVerify, //nolint:gosec // 仅在用户显式配置时生效
			},
			ResponseHeaderTimeout: s.cfg.Timeout,
		}
	}

	client, err := osgo.NewClient(osgo.Config{
		Addresses:  s.cfg.Addresses,
		Username:   s.cfg.Username,
		Password:   s.cfg.Password,
		MaxRetries: s.cfg.MaxRetries,
		Transport:  rt,
	})
	if err != nil {
		return fmt.Errorf("opensearch: create client failed: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if err := pingClient(pingCtx, client); err != nil {
		return fmt.Errorf("opensearch: initial ping failed: %w", err)
	}

	s.mu.Lock()
	s.client = client
	s.started = true
	s.mu.Unlock()
	return nil
}

// Stop 幂等停止 OpenSearch Starter。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	s.started = false
	s.client = nil
	s.mu.Unlock()
	return nil
}

// HealthCheck 实现 tenon.HealthChecker 接口。
func (s *Starter) HealthCheck(ctx context.Context) error {
	return s.Ping(ctx)
}

// Ping 探测 OpenSearch 集群可达性。
func (s *Starter) Ping(ctx context.Context) error {
	client, err := s.requireClient()
	if err != nil {
		return err
	}
	return pingClient(ctx, client)
}

// EnsureIndex 确保索引存在；若不存在则创建并应用 mapping。
func (s *Starter) EnsureIndex(ctx context.Context, index string, mapping json.RawMessage) error {
	if strings.TrimSpace(index) == "" {
		return errors.New("opensearch: index cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return err
	}

	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, "/"+url.PathEscape(index), nil)
	if err != nil {
		return err
	}
	headResp, err := client.Perform(headReq)
	if err != nil {
		return fmt.Errorf("opensearch: check index %q failed: %w", index, err)
	}
	_ = headResp.Body.Close()
	if headResp.StatusCode == http.StatusOK {
		return nil
	}
	if headResp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("opensearch: unexpected status %d checking index %q", headResp.StatusCode, index)
	}

	var body io.Reader
	if len(bytes.TrimSpace(mapping)) > 0 {
		body = bytes.NewReader(mapping)
	}
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, "/"+url.PathEscape(index), body)
	if err != nil {
		return err
	}
	if body != nil {
		putReq.Header.Set("Content-Type", "application/json")
	}
	putResp, err := client.Perform(putReq)
	if err != nil {
		return fmt.Errorf("opensearch: create index %q failed: %w", index, err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(putResp.Body, 4096))
		return fmt.Errorf("opensearch: create index %q failed (status %d): %s", index, putResp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Index 写入或覆盖单条文档。
func (s *Starter) Index(ctx context.Context, index string, doc search.Document) error {
	if strings.TrimSpace(index) == "" {
		return errors.New("opensearch: index cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return err
	}

	raw, err := json.Marshal(doc.Body)
	if err != nil {
		return fmt.Errorf("opensearch: marshal document failed: %w", err)
	}

	method := http.MethodPost
	path := "/" + url.PathEscape(index) + "/_doc"
	if strings.TrimSpace(doc.ID) != "" {
		method = http.MethodPut
		path += "/" + url.PathEscape(doc.ID)
	}

	req, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Perform(req)
	if err != nil {
		return fmt.Errorf("opensearch: index document failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("opensearch: index document failed (status %d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// BulkIndex 批量写入文档（NDJSON 协议）。
func (s *Starter) BulkIndex(ctx context.Context, index string, docs []search.Document) error {
	if strings.TrimSpace(index) == "" {
		return errors.New("opensearch: index cannot be empty")
	}
	if len(docs) == 0 {
		return nil
	}
	client, err := s.requireClient()
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	for _, doc := range docs {
		meta := map[string]any{"_index": index}
		if strings.TrimSpace(doc.ID) != "" {
			meta["_id"] = doc.ID
		}
		metaLine, err := json.Marshal(map[string]any{"index": meta})
		if err != nil {
			return err
		}
		bodyLine, err := json.Marshal(doc.Body)
		if err != nil {
			return err
		}
		buf.Write(metaLine)
		buf.WriteByte('\n')
		buf.Write(bodyLine)
		buf.WriteByte('\n')
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/"+url.PathEscape(index)+"/_bulk", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")

	resp, err := client.Perform(req)
	if err != nil {
		return fmt.Errorf("opensearch: bulk index failed: %w", err)
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("opensearch: bulk index failed (status %d): %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	var bulkRes struct {
		Errors bool `json:"errors"`
	}
	if err := json.Unmarshal(rawResp, &bulkRes); err == nil && bulkRes.Errors {
		return errors.New("opensearch: bulk index completed with partial item errors")
	}
	return nil
}

// Delete 按 ID 删除文档（404 幂等视为成功）。
func (s *Starter) Delete(ctx context.Context, index string, id string) error {
	if strings.TrimSpace(index) == "" || strings.TrimSpace(id) == "" {
		return errors.New("opensearch: index and id cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "/"+url.PathEscape(index)+"/_doc/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	resp, err := client.Perform(req)
	if err != nil {
		return fmt.Errorf("opensearch: delete document failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("opensearch: delete document failed (status %d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Search 执行通用结构化与关键词检索。
func (s *Starter) Search(ctx context.Context, q search.Query) (*search.Result, error) {
	if strings.TrimSpace(q.Index) == "" {
		return nil, errors.New("opensearch: query index cannot be empty")
	}
	client, err := s.requireClient()
	if err != nil {
		return nil, err
	}

	dsl := buildSearchDSL(q)
	rawReq, err := json.Marshal(dsl)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/"+url.PathEscape(q.Index)+"/_search", bytes.NewReader(rawReq))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Perform(req)
	if err != nil {
		return nil, fmt.Errorf("opensearch: search failed: %w", err)
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("opensearch: search failed (status %d): %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	var osResp struct {
		Hits struct {
			Total struct {
				Value int64 `json:"value"`
			} `json:"total"`
			Hits []struct {
				ID     string          `json:"_id"`
				Score  float64         `json:"_score"`
				Source json.RawMessage `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(rawResp, &osResp); err != nil {
		return nil, fmt.Errorf("opensearch: decode search response failed: %w", err)
	}

	hits := make([]search.Hit, 0, len(osResp.Hits.Hits))
	for _, h := range osResp.Hits.Hits {
		hits = append(hits, search.Hit{
			ID:     h.ID,
			Score:  h.Score,
			Source: h.Source,
		})
	}
	return &search.Result{
		Total: osResp.Hits.Total.Value,
		Hits:  hits,
	}, nil
}

func (s *Starter) requireClient() (*osgo.Client, error) {
	s.mu.Lock()
	client := s.client
	started := s.started
	s.mu.Unlock()
	if !started || client == nil {
		return nil, errors.New("opensearch: starter not started")
	}
	return client, nil
}

func pingClient(ctx context.Context, client *osgo.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return err
	}
	resp, err := client.Perform(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("opensearch: ping returned status %d", resp.StatusCode)
	}
	return nil
}

func buildSearchDSL(q search.Query) map[string]any {
	body := map[string]any{}
	if q.Offset > 0 {
		body["from"] = q.Offset
	}
	if q.Limit > 0 {
		body["size"] = q.Limit
	}

	boolClause := map[string]any{}
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		boolClause["must"] = []any{
			map[string]any{
				"query_string": map[string]any{
					"query": kw,
				},
			},
		}
	}
	if len(q.Filters) > 0 {
		filters := make([]any, 0, len(q.Filters))
		for k, v := range q.Filters {
			filters = append(filters, map[string]any{
				"term": map[string]any{k: v},
			})
		}
		boolClause["filter"] = filters
	}
	if len(boolClause) > 0 {
		body["query"] = map[string]any{"bool": boolClause}
	} else {
		body["query"] = map[string]any{"match_all": map[string]any{}}
	}

	if len(q.Sort) > 0 {
		sorts := make([]any, 0, len(q.Sort))
		for _, sf := range q.Sort {
			order := string(sf.Order)
			if order == "" {
				order = string(search.SortDesc)
			}
			sorts = append(sorts, map[string]any{
				sf.Field: map[string]any{"order": order},
			})
		}
		body["sort"] = sorts
	}
	return body
}
