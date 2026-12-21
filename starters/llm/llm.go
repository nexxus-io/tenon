// Package llm 提供 Tenon 的大模型连接器 Starter（纯标准库 net/http，兼容 OpenAI 与标准 Rerank 协议），
// 同时实现 ai.ChatClient、ai.Embedder、ai.Reranker、tenon.Module 与 HealthChecker。
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nexxus-io/tenon/ai"
	"github.com/nexxus-io/tenon/config"
)

// Config 定义 LLM Starter 的配置结构，支持多模型/多供应商实例隔离。
type Config struct {
	InstanceName       string            `json:"instance_name"`
	BaseURL            string            `json:"base_url"`
	APIKey             string            `json:"api_key"`
	AllowEmptyAPIKey   bool              `json:"allow_empty_api_key"`
	DefaultChatModel   string            `json:"default_chat_model"`
	DefaultEmbedModel  string            `json:"default_embed_model"`
	DefaultRerankModel string            `json:"default_rerank_model"`
	Timeout            time.Duration     `json:"timeout"`
	ChatPath           string            `json:"chat_path"`
	EmbedPath          string            `json:"embed_path"`
	RerankPath         string            `json:"rerank_path"`
	Headers            map[string]string `json:"headers"`
}

// DefaultConfig 返回 LLM Starter 内置默认配置。
func DefaultConfig() Config {
	return Config{
		InstanceName: "llm",
		Timeout:      60 * time.Second,
		ChatPath:     "/chat/completions",
		EmbedPath:    "/embeddings",
		RerankPath:   "/rerank",
	}
}

// Validate 执行 Fail-Fast 校验：BaseURL 与 APIKey 默认必填，绝不静默回退本地地址。
func (c Config) Validate() error {
	if strings.TrimSpace(c.InstanceName) == "" {
		return errors.New("llm: instance_name cannot be empty")
	}
	base := strings.TrimSpace(c.BaseURL)
	if base == "" {
		return errors.New("llm: base_url is required")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return fmt.Errorf("llm: invalid base_url %q (expected http(s)://...)", c.BaseURL)
	}
	if !c.AllowEmptyAPIKey && strings.TrimSpace(c.APIKey) == "" {
		return errors.New("llm: api_key is required (set allow_empty_api_key=true for local unauthenticated endpoints)")
	}
	if c.Timeout <= 0 {
		return errors.New("llm: timeout must be positive")
	}
	return nil
}

// Option 定义 LLM Starter 的代码级配置选项。
type Option = config.Option[Config]

func WithInstanceName(name string) Option {
	return func(c *Config) { c.InstanceName = strings.TrimSpace(name) }
}

func WithBaseURL(baseURL string) Option {
	return func(c *Config) { c.BaseURL = strings.TrimSpace(baseURL) }
}

func WithAPIKey(apiKey string) Option {
	return func(c *Config) { c.APIKey = strings.TrimSpace(apiKey) }
}

func WithAllowEmptyAPIKey(allow bool) Option {
	return func(c *Config) { c.AllowEmptyAPIKey = allow }
}

func WithDefaultChatModel(model string) Option {
	return func(c *Config) { c.DefaultChatModel = strings.TrimSpace(model) }
}

func WithDefaultEmbedModel(model string) Option {
	return func(c *Config) { c.DefaultEmbedModel = strings.TrimSpace(model) }
}

func WithDefaultRerankModel(model string) Option {
	return func(c *Config) { c.DefaultRerankModel = strings.TrimSpace(model) }
}

func WithTimeout(d time.Duration) Option {
	return func(c *Config) { c.Timeout = d }
}

func WithPaths(chatPath, embedPath, rerankPath string) Option {
	return func(c *Config) {
		if strings.TrimSpace(chatPath) != "" {
			c.ChatPath = chatPath
		}
		if strings.TrimSpace(embedPath) != "" {
			c.EmbedPath = embedPath
		}
		if strings.TrimSpace(rerankPath) != "" {
			c.RerankPath = rerankPath
		}
	}
}

func WithHeaders(headers map[string]string) Option {
	return func(c *Config) {
		if len(headers) > 0 {
			c.Headers = maps.Clone(headers)
		}
	}
}

// Starter 是兼容 OpenAI 与标准 Rerank 协议的大模型连接器，
// 实现 ai.ChatClient、ai.Embedder、ai.Reranker、tenon.Module 与 tenon.HealthChecker。
type Starter struct {
	cfg       Config
	transport http.RoundTripper

	mu         sync.Mutex
	httpClient *http.Client
	started    bool
}

// New 通过三层配置覆盖创建 LLM Starter 实例。
func New(src config.ConfigSource, opts ...Option) (*Starter, error) {
	cfg, err := config.Bind(DefaultConfig(), src, opts...)
	if err != nil {
		return nil, err
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Starter{
		cfg: cfg,
	}, nil
}

// SetTransport 设置自定义 http.RoundTripper（用于代理、链路追踪或离线单元测试）。
func (s *Starter) SetTransport(rt http.RoundTripper) {
	s.mu.Lock()
	s.transport = rt
	s.mu.Unlock()
}

// Config 返回生效后的配置副本。
func (s *Starter) Config() Config {
	cp := s.cfg
	if len(s.cfg.Headers) > 0 {
		cp.Headers = maps.Clone(s.cfg.Headers)
	}
	return cp
}

// Name 实现 tenon.Module 接口。
func (s *Starter) Name() string {
	return s.cfg.InstanceName
}

// Init 校验配置合法性。
func (s *Starter) Init(context.Context) error {
	return s.cfg.Validate()
}

// Start 初始化底层 HTTP 客户端。
func (s *Starter) Start(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		return errors.New("llm: starter already started")
	}
	s.httpClient = &http.Client{
		Timeout:   s.cfg.Timeout,
		Transport: s.transport,
	}
	s.started = true
	return nil
}

// Stop 幂等关闭空闲 HTTP 连接并重置状态。
func (s *Starter) Stop(context.Context) error {
	s.mu.Lock()
	client := s.httpClient
	s.httpClient = nil
	s.started = false
	s.mu.Unlock()

	if client != nil {
		client.CloseIdleConnections()
	}
	return nil
}

// HealthCheck 检查 LLM Starter 是否已启动并就绪。
func (s *Starter) HealthCheck(context.Context) error {
	s.mu.Lock()
	started := s.started
	client := s.httpClient
	s.mu.Unlock()

	if !started || client == nil {
		return errors.New("llm: starter not started")
	}
	return nil
}

// Chat 执行非流式对话补全。
func (s *Starter) Chat(ctx context.Context, req ai.ChatRequest) (*ai.ChatResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	model := firstNonEmpty(req.Model, s.cfg.DefaultChatModel)
	if model == "" {
		return nil, errors.New("llm: chat model is required")
	}

	payload := map[string]any{
		"model":    model,
		"messages": req.Messages,
		"stream":   false,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}

	var apiResp struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage ai.Usage `json:"usage"`
	}
	if err := s.doJSON(ctx, s.cfg.ChatPath, payload, &apiResp); err != nil {
		return nil, err
	}
	if len(apiResp.Choices) == 0 {
		return nil, errors.New("llm: empty choices in chat response")
	}

	return &ai.ChatResponse{
		Model:        firstNonEmpty(apiResp.Model, model),
		Content:      apiResp.Choices[0].Message.Content,
		FinishReason: apiResp.Choices[0].FinishReason,
		Usage:        apiResp.Usage,
	}, nil
}

// ChatStream 执行 SSE 流式对话补全。
func (s *Starter) ChatStream(ctx context.Context, req ai.ChatRequest) (ai.Stream, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	model := firstNonEmpty(req.Model, s.cfg.DefaultChatModel)
	if model == "" {
		return nil, errors.New("llm: chat model is required")
	}

	payload := map[string]any{
		"model":    model,
		"messages": req.Messages,
		"stream":   true,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}

	resp, err := s.doRaw(ctx, s.cfg.ChatPath, payload, "text/event-stream")
	if err != nil {
		return nil, err
	}
	return &sseStream{
		body:    resp.Body,
		scanner: bufio.NewScanner(resp.Body),
	}, nil
}

// Embed 执行文本向量化。
func (s *Starter) Embed(ctx context.Context, req ai.EmbedRequest) (*ai.EmbedResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	model := firstNonEmpty(req.Model, s.cfg.DefaultEmbedModel)
	if model == "" {
		return nil, errors.New("llm: embed model is required")
	}

	payload := map[string]any{
		"model": model,
		"input": req.Inputs,
	}

	var apiResp struct {
		Model string `json:"model"`
		Data  []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage ai.Usage `json:"usage"`
	}
	if err := s.doJSON(ctx, s.cfg.EmbedPath, payload, &apiResp); err != nil {
		return nil, err
	}

	vectors := make([][]float32, len(apiResp.Data))
	for i, item := range apiResp.Data {
		idx := item.Index
		if idx < 0 || idx >= len(vectors) {
			idx = i
		}
		vectors[idx] = item.Embedding
	}
	return &ai.EmbedResponse{
		Model:   firstNonEmpty(apiResp.Model, model),
		Vectors: vectors,
		Usage:   apiResp.Usage,
	}, nil
}

// Rerank 执行文档相关性重排（兼容 Jina / SiliconFlow / vLLM / Cohere 风格协议）。
func (s *Starter) Rerank(ctx context.Context, req ai.RerankRequest) (*ai.RerankResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	model := firstNonEmpty(req.Model, s.cfg.DefaultRerankModel)
	if model == "" {
		return nil, errors.New("llm: rerank model is required")
	}

	payload := map[string]any{
		"model":            model,
		"query":            req.Query,
		"documents":        req.Documents,
		"return_documents": req.ReturnDocuments,
	}
	if req.TopN > 0 {
		payload["top_n"] = req.TopN
	}

	var apiResp struct {
		Model   string `json:"model"`
		Results []struct {
			Index          int             `json:"index"`
			RelevanceScore float64         `json:"relevance_score"`
			Score          float64         `json:"score"`
			Document       json.RawMessage `json:"document"`
		} `json:"results"`
		Usage ai.Usage `json:"usage"`
	}
	if err := s.doJSON(ctx, s.cfg.RerankPath, payload, &apiResp); err != nil {
		return nil, err
	}

	results := make([]ai.RerankResult, 0, len(apiResp.Results))
	for _, item := range apiResp.Results {
		score := item.RelevanceScore
		if score == 0 && item.Score != 0 {
			score = item.Score
		}
		docText := extractRerankDocument(item.Document)
		if docText == "" && req.ReturnDocuments && item.Index >= 0 && item.Index < len(req.Documents) {
			docText = req.Documents[item.Index]
		}
		results = append(results, ai.RerankResult{
			Index:    item.Index,
			Score:    score,
			Document: docText,
		})
	}
	return &ai.RerankResponse{
		Model:   firstNonEmpty(apiResp.Model, model),
		Results: results,
		Usage:   apiResp.Usage,
	}, nil
}

func (s *Starter) requireClient() (*http.Client, error) {
	s.mu.Lock()
	client := s.httpClient
	started := s.started
	s.mu.Unlock()
	if !started || client == nil {
		return nil, errors.New("llm: starter not started")
	}
	return client, nil
}

func (s *Starter) doRaw(ctx context.Context, endpointPath string, payload any, accept string) (*http.Response, error) {
	client, err := s.requireClient()
	if err != nil {
		return nil, err
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("llm: marshal request failed: %w", err)
	}

	targetURL := s.cfg.BaseURL + "/" + strings.TrimLeft(endpointPath, "/")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if accept != "" {
		httpReq.Header.Set("Accept", accept)
	}
	if s.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+s.cfg.APIKey)
	}
	for k, v := range s.cfg.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("llm: request %s failed: %w", endpointPath, err)
	}
	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("llm: endpoint %s returned status %d: %s", endpointPath, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	return resp, nil
}

func (s *Starter) doJSON(ctx context.Context, endpointPath string, payload any, out any) error {
	resp, err := s.doRaw(ctx, endpointPath, payload, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out); err != nil {
		return fmt.Errorf("llm: decode response from %s failed: %w", endpointPath, err)
	}
	return nil
}

type sseStream struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
	closed  bool
}

func (s *sseStream) Next(ctx context.Context) (*ai.StreamChunk, error) {
	if s.closed {
		return nil, io.EOF
	}
	for s.scanner.Scan() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		line := strings.TrimSpace(s.scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			return nil, io.EOF
		}

		var frame struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *ai.Usage `json:"usage,omitempty"`
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			return nil, fmt.Errorf("llm: decode stream chunk failed: %w", err)
		}
		chunk := &ai.StreamChunk{Usage: frame.Usage}
		if len(frame.Choices) > 0 {
			chunk.Delta = frame.Choices[0].Delta.Content
			chunk.FinishReason = frame.Choices[0].FinishReason
		}
		return chunk, nil
	}
	if err := s.scanner.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (s *sseStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.body.Close()
}

func extractRerankDocument(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asStr string
	if err := json.Unmarshal(trimmed, &asStr); err == nil {
		return asStr
	}
	var asObj struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &asObj); err == nil {
		return asObj.Text
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
