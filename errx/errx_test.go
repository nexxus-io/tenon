package errx

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestErrorFactoriesAndHelpers(t *testing.T) {
	base := Unauthorized("AUTH_INVALID_TOKEN", "令牌无效")
	if base.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", base.HTTPStatus)
	}

	cause := errors.New("token expired")
	enriched := base.WithCause(cause).WithDetail("token_prefix", "ka1.")
	// 验证不可变克隆：原实例不应被污染
	if base.Cause != nil || len(base.Details) != 0 {
		t.Fatal("base error should not be mutated")
	}

	wrapped := fmt.Errorf("middleware: %w", enriched)
	if !errors.Is(wrapped, base) {
		t.Fatal("expected errors.Is to match by error code")
	}
	if !errors.Is(wrapped, cause) {
		t.Fatal("expected errors.Is to unwrap cause")
	}

	extracted, ok := FromError(wrapped)
	if !ok {
		t.Fatal("expected FromError to succeed")
	}
	if extracted.Code != "AUTH_INVALID_TOKEN" || extracted.Details["token_prefix"] != "ka1." {
		t.Fatalf("unexpected extracted error: %+v", extracted)
	}
	if HTTPStatus(wrapped) != http.StatusUnauthorized {
		t.Fatalf("expected HTTPStatus 401, got %d", HTTPStatus(wrapped))
	}
	if HTTPStatus(errors.New("plain")) != http.StatusInternalServerError {
		t.Fatal("expected plain error to default to 500")
	}
}
