package ai

import (
	"context"
	"errors"
	"strings"
)

// Role 表示对话消息角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message 表示单条对话消息。
type Message struct {
	Role       Role   `json:"role"`
	Content    string `json:"content"`
	Name       string `json:"name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// Usage 记录模型调用的 Token 消耗统计。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ChatRequest 定义对话补全请求参数。
type ChatRequest struct {
	Model       string         `json:"model,omitempty"`
	Messages    []Message      `json:"messages"`
	Temperature *float64       `json:"temperature,omitempty"`
	MaxTokens   int            `json:"max_tokens,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// Validate 校验对话请求基本合法性。
func (r ChatRequest) Validate() error {
	if len(r.Messages) == 0 {
		return errors.New("ai: chat messages cannot be empty")
	}
	if r.MaxTokens < 0 {
		return errors.New("ai: max_tokens cannot be negative")
	}
	return nil
}

// ChatResponse 表示非流式对话响应结果。
type ChatResponse struct {
	Model        string `json:"model"`
	Content      string `json:"content"`
	FinishReason string `json:"finish_reason,omitempty"`
	Usage        Usage  `json:"usage"`
}

// StreamChunk 表示流式对话输出的增量分片。
type StreamChunk struct {
	Delta        string `json:"delta"`
	FinishReason string `json:"finish_reason,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`
}

// Stream 定义流式对话读取器；流结束时 Next 必须返回 io.EOF。
type Stream interface {
	Next(ctx context.Context) (*StreamChunk, error)
	Close() error
}

// EmbedRequest 定义向量化请求参数。
type EmbedRequest struct {
	Model  string   `json:"model,omitempty"`
	Inputs []string `json:"inputs"`
}

// Validate 校验向量化请求基本合法性。
func (r EmbedRequest) Validate() error {
	if len(r.Inputs) == 0 {
		return errors.New("ai: embed inputs cannot be empty")
	}
	return nil
}

// EmbedResponse 表示向量化响应结果。
type EmbedResponse struct {
	Model   string      `json:"model"`
	Vectors [][]float32 `json:"vectors"`
	Usage   Usage       `json:"usage"`
}

// RerankRequest 定义检索重排请求参数，用于支撑 RAG 混合检索重排。
type RerankRequest struct {
	Model           string         `json:"model,omitempty"`
	Query           string         `json:"query"`
	Documents       []string       `json:"documents"`
	TopN            int            `json:"top_n,omitempty"`
	ReturnDocuments bool           `json:"return_documents,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
}

// Validate 校验重排请求基本合法性。
func (r RerankRequest) Validate() error {
	if strings.TrimSpace(r.Query) == "" {
		return errors.New("ai: rerank query cannot be empty")
	}
	if len(r.Documents) == 0 {
		return errors.New("ai: rerank documents cannot be empty")
	}
	if r.TopN < 0 {
		return errors.New("ai: rerank top_n cannot be negative")
	}
	return nil
}

// RerankResult 表示单条重排后的文档得分与原始索引位置。
type RerankResult struct {
	Index    int     `json:"index"`
	Score    float64 `json:"score"`
	Document string  `json:"document,omitempty"`
}

// RerankResponse 表示重排结果集（按相关性得分降序排列）。
type RerankResponse struct {
	Model   string         `json:"model"`
	Results []RerankResult `json:"results"`
	Usage   Usage          `json:"usage"`
}

// ChatClient 定义大模型对话能力 SPI（由 starters/llm 实现）。
type ChatClient interface {
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
	ChatStream(ctx context.Context, req ChatRequest) (Stream, error)
}

// Embedder 定义文本向量化能力 SPI（由 starters/llm 实现）。
type Embedder interface {
	Embed(ctx context.Context, req EmbedRequest) (*EmbedResponse, error)
}

// Reranker 定义文档相关性重排能力 SPI（由 starters/llm 等实现，支撑 RAG 混合检索）。
type Reranker interface {
	Rerank(ctx context.Context, req RerankRequest) (*RerankResponse, error)
}
