package ai

import (
	"context"
	"testing"
)

type stubReranker struct{}

func (stubReranker) Rerank(_ context.Context, req RerankRequest) (*RerankResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	return &RerankResponse{
		Model: req.Model,
		Results: []RerankResult{
			{Index: 0, Score: 0.98, Document: req.Documents[0]},
		},
	}, nil
}

func TestAIRequestValidationAndRerankerSPI(t *testing.T) {
	if err := (ChatRequest{}).Validate(); err == nil {
		t.Fatal("expected error for empty chat messages")
	}
	if err := (ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}}).Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if err := (EmbedRequest{}).Validate(); err == nil {
		t.Fatal("expected error for empty embed inputs")
	}
	if err := (EmbedRequest{Inputs: []string{"tenon"}}).Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if err := (RerankRequest{Query: "", Documents: []string{"doc"}}).Validate(); err == nil {
		t.Fatal("expected error for empty rerank query")
	}
	if err := (RerankRequest{Query: "q", Documents: nil}).Validate(); err == nil {
		t.Fatal("expected error for empty rerank documents")
	}
	if err := (RerankRequest{Query: "q", Documents: []string{"doc"}, TopN: -1}).Validate(); err == nil {
		t.Fatal("expected error for negative top_n")
	}

	var r Reranker = stubReranker{}
	resp, err := r.Rerank(context.Background(), RerankRequest{
		Model:           "bge-reranker-v2",
		Query:           "tenon framework",
		Documents:       []string{"Tenon is a Go modular backend foundation."},
		TopN:            1,
		ReturnDocuments: true,
	})
	if err != nil {
		t.Fatalf("Rerank failed: %v", err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Score <= 0 {
		t.Fatalf("unexpected rerank response: %+v", resp)
	}
}
