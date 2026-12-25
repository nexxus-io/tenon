package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/event"
	"github.com/nexxus-io/tenon/httpserver"
)

type memAuditStore struct {
	mu     sync.Mutex
	events []Event
}

func (s *memAuditStore) Ping(context.Context) error { return nil }
func (s *memAuditStore) Insert(_ context.Context, evt Event) error {
	s.mu.Lock()
	s.events = append(s.events, evt)
	s.mu.Unlock()
	return nil
}
func (s *memAuditStore) List(_ context.Context, q Query) ([]Event, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []Event
	for _, e := range s.events {
		if q.ActorID != "" && e.ActorID != q.ActorID {
			continue
		}
		if q.Outcome != "" && e.Outcome != q.Outcome {
			continue
		}
		if q.Action != "" && e.Action != q.Action {
			continue
		}
		if q.TargetKind != "" && e.TargetKind != q.TargetKind {
			continue
		}
		if q.From != nil && e.OccurredAt.Before(*q.From) {
			continue
		}
		if q.To != nil && e.OccurredAt.After(*q.To) {
			continue
		}
		matched = append(matched, e)
	}
	return matched, int64(len(matched)), nil
}

func TestAuditRecordPublishAndHTTPQuery(t *testing.T) {
	store := &memAuditStore{}
	bus := event.NewInMemoryBus()
	var busHits atomic.Int32
	_, _ = bus.Subscribe(TopicAuditRecorded, func(context.Context, event.Event) error {
		busHits.Add(1)
		return nil
	})

	mod, err := NewWithStore(store, Options{Publisher: bus})
	if err != nil {
		t.Fatalf("NewWithStore failed: %v", err)
	}
	var _ tenon.Module = mod
	var _ tenon.HealthChecker = mod

	ctx := context.Background()
	// 非法事件必须 Fail-Fast 报错
	if _, err := mod.Service().Record(ctx, Event{Outcome: "invalid"}); !errors.Is(err, ErrInvalidAuditEvent) {
		t.Fatalf("expected ErrInvalidAuditEvent, got %v", err)
	}

	recorded, err := mod.Service().Record(ctx, Event{
		ActorID:    "usr_admin",
		ActorKind:  "user",
		Outcome:    OutcomeSuccess,
		Action:     "role.create",
		TargetKind: "role",
		TargetID:   "rol_123",
	})
	if err != nil || len(recorded.ID) != 32 {
		t.Fatalf("Record failed: evt=%+v err=%v", recorded, err)
	}
	if busHits.Load() != 1 {
		t.Fatalf("expected 1 published audit event, got %d", busHits.Load())
	}

	srv := httpserver.New()
	noopAuth := func(next http.Handler) http.Handler { return next }
	mod.RegisterRoutes(srv.Router(), noopAuth, nil)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/audit/events?actor_id=usr_admin&outcome=success", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Total int64   `json:"total"`
		Items []Event `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("unexpected audit query response: %+v err=%v", resp, err)
	}
}

func TestAuditQueryTargetKindAndTimeRange(t *testing.T) {
	store := &memAuditStore{}
	mod, err := NewWithStore(store, Options{})
	if err != nil {
		t.Fatalf("NewWithStore failed: %v", err)
	}
	ctx := context.Background()
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	_, _ = mod.Service().Record(ctx, Event{ActorID: "u1", ActorKind: "user", Outcome: OutcomeSuccess, Action: "user.create", TargetKind: "user", TargetID: "u2", OccurredAt: t1})
	_, _ = mod.Service().Record(ctx, Event{ActorID: "u1", ActorKind: "user", Outcome: OutcomeSuccess, Action: "role.update", TargetKind: "role", TargetID: "r1", OccurredAt: t2})
	_, _ = mod.Service().Record(ctx, Event{ActorID: "u1", ActorKind: "user", Outcome: OutcomeSuccess, Action: "role.delete", TargetKind: "role", TargetID: "r2", OccurredAt: t3})

	srv := httpserver.New()
	noopAuth := func(next http.Handler) http.Handler { return next }
	mod.RegisterRoutes(srv.Router(), noopAuth, nil)

	// 1. 按 target_kind + 合法 RFC3339 时间区间筛选
	rec := httptest.NewRecorder()
	url := "/api/v1/audit/events?target_kind=role&from=2026-12-21T00:00:00Z&to=2026-12-23T00:00:00Z"
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Total int64   `json:"total"`
		Items []Event `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].TargetID != "r1" {
		t.Fatalf("unexpected filtered audit response: %+v err=%v", resp, err)
	}

	// 2. 非法 from 格式返回 400
	recBadFrom := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBadFrom, httptest.NewRequest(http.MethodGet, "/api/v1/audit/events?from=2026-12-21", nil))
	if recBadFrom.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid from, got %d body=%s", recBadFrom.Code, recBadFrom.Body.String())
	}

	// 3. 非法 to 格式返回 400
	recBadTo := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBadTo, httptest.NewRequest(http.MethodGet, "/api/v1/audit/events?to=not-a-time", nil))
	if recBadTo.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid to, got %d body=%s", recBadTo.Code, recBadTo.Body.String())
	}
}
