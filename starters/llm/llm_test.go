package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/ai"
	"github.com/nexxus-io/tenon/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestLLMFailFastAndMultiInstanceIsolation(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected fail-fast error when base_url and api_key missing")
	}
	if _, err := New(nil, WithBaseURL("https://api.example.com/v1")); err == nil {
		t.Fatal("expected fail-fast error when api_key missing")
	}
	// 显式允许本地无鉴权端点（如 Ollama）
	if _, err := New(nil, WithBaseURL("http://ollama.internal:11434/v1"), WithAllowEmptyAPIKey(true)); err != nil {
		t.Fatalf("unexpected error with AllowEmptyAPIKey: %v", err)
	}

	src := config.NewMemorySource("cfg", map[string]any{
		"ai": map[string]any{
			"chat": map[string]any{
				"base_url":           "https://chat.internal/v1",
				"api_key":            "sk-chat",
				"default_chat_model": "qwen-max",
			},
			"rerank": map[string]any{
				"base_url":             "https://rerank.internal/v1",
				"api_key":              "sk-rerank",
				"default_rerank_model": "bge-reranker-v2-m3",
			},
		},
	})
	chatSt, err := New(src.Sub("ai.chat"), WithInstanceName("llm-chat"))
	if err != nil {
		t.Fatalf("New chatSt failed: %v", err)
	}
	rerankSt, err := New(src.Sub("ai.rerank"), WithInstanceName("llm-rerank"))
	if err != nil {
		t.Fatalf("New rerankSt failed: %v", err)
	}
	if chatSt.Name() == rerankSt.Name() {
		t.Fatal("multi-instance names must be isolated")
	}
}

func TestLLMChatStreamEmbedAndRerank(t *testing.T) {
	st, err := New(
		nil,
		WithBaseURL("https://llm.internal/v1"),
		WithAPIKey("sk-tenon-key"),
		WithDefaultChatModel("gpt-4o-mini"),
		WithDefaultEmbedModel("text-embedding-3-small"),
		WithDefaultRerankModel("bge-reranker-v2"),
	)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	var _ ai.ChatClient = st
	var _ ai.Embedder = st
	var _ ai.Reranker = st
	var _ tenon.Module = st
	var _ tenon.HealthChecker = st

	st.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer sk-tenon-key" {
			t.Fatalf("missing or wrong Authorization header: %q", req.Header.Get("Authorization"))
		}
		switch req.URL.Path {
		case "/v1/chat/completions":
			bodyBytes, _ := io.ReadAll(req.Body)
			if strings.Contains(string(bodyBytes), `"stream":true`) {
				sse := "data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n" +
					"data: {\"choices\":[{\"delta\":{\"content\":\"Tenon\"},\"finish_reason\":\"stop\"}]}\n\n" +
					"data: [DONE]\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{
					"model": "gpt-4o-mini",
					"choices": [{"message": {"content": "pong"}, "finish_reason": "stop"}],
					"usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}
				}`)),
			}, nil
		case "/v1/embeddings":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{
					"model": "text-embedding-3-small",
					"data": [{"index": 0, "embedding": [0.1, 0.2, 0.3]}],
					"usage": {"prompt_tokens": 3, "total_tokens": 3}
				}`)),
			}, nil
		case "/v1/rerank":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{
					"model": "bge-reranker-v2",
					"results": [
						{"index": 1, "relevance_score": 0.96, "document": {"text": "Tenon Go Framework"}},
						{"index": 0, "relevance_score": 0.42, "document": "Other doc"}
					]
				}`)),
			}, nil
		default:
			t.Fatalf("unexpected path: %s", req.URL.Path)
			return nil, nil
		}
	}))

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

	// 1. 非流式 Chat
	chatResp, err := st.Chat(ctx, ai.ChatRequest{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
	})
	if err != nil || chatResp.Content != "pong" || chatResp.Usage.TotalTokens != 7 {
		t.Fatalf("unexpected Chat response: %+v err=%v", chatResp, err)
	}

	// 2. 流式 ChatStream
	stream, err := st.ChatStream(ctx, ai.ChatRequest{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "greet"}},
	})
	if err != nil {
		t.Fatalf("ChatStream failed: %v", err)
	}
	var merged strings.Builder
	for {
		chunk, nextErr := stream.Next(ctx)
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			t.Fatalf("stream.Next failed: %v", nextErr)
		}
		merged.WriteString(chunk.Delta)
	}
	_ = stream.Close()
	if merged.String() != "Hello Tenon" {
		t.Fatalf("expected streamed content 'Hello Tenon', got %q", merged.String())
	}

	// 3. Embed
	embedResp, err := st.Embed(ctx, ai.EmbedRequest{Inputs: []string{"tenon"}})
	if err != nil || len(embedResp.Vectors) != 1 || len(embedResp.Vectors[0]) != 3 {
		t.Fatalf("unexpected Embed response: %+v err=%v", embedResp, err)
	}

	// 4. Rerank
	rerankResp, err := st.Rerank(ctx, ai.RerankRequest{
		Query:           "Go modular framework",
		Documents:       []string{"Other doc", "Tenon Go Framework"},
		TopN:            2,
		ReturnDocuments: true,
	})
	if err != nil || len(rerankResp.Results) != 2 {
		t.Fatalf("unexpected Rerank response: %+v err=%v", rerankResp, err)
	}
	if rerankResp.Results[0].Index != 1 || rerankResp.Results[0].Score != 0.96 || rerankResp.Results[0].Document != "Tenon Go Framework" {
		t.Fatalf("unexpected top rerank item: %+v", rerankResp.Results[0])
	}

	if err := st.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}
