// Package audit 提供 Tenon 的系统审计事件落库、事件总线广播与 /api/v1/audit/events 查询模块。
package audit

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/event"
	"github.com/nexxus-io/tenon/httpserver"
)

//go:embed sql/001_audit.sql
var schemaSQL string

// SchemaSQL 返回 Navicat 兼容的 audit Schema 建表 SQL。
func SchemaSQL() string { return schemaSQL }

// Migrate 在目标 PostgreSQL 连接池上幂等执行 audit Schema 建表。
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("audit: postgres pool is required")
	}
	_, err := pool.Exec(ctx, schemaSQL)
	return err
}

const (
	OutcomeSuccess = "success"
	OutcomeDenied  = "denied"
	OutcomeFailure = "failure"

	// TopicAuditRecorded 发布到 tenon/event 总线的审计事件主题。
	TopicAuditRecorded = "tenon.audit.recorded"
)

var ErrInvalidAuditEvent = errx.BadRequest("AUDIT_INVALID_EVENT", "审计事件字段不合法")

// Event 表示一条系统安全审计事件。
type Event struct {
	ID         string    `json:"id"`
	ActorID    string    `json:"actor_id"`
	ActorKind  string    `json:"actor_kind"`
	Outcome    string    `json:"outcome"`
	Action     string    `json:"action"`
	TargetKind string    `json:"target_kind"`
	TargetID   string    `json:"target_id"`
	RequestID  string    `json:"request_id,omitempty"`
	ReasonCode string    `json:"reason_code,omitempty"`
	PrevHash   string    `json:"prev_hash,omitempty"`
	RecordHash string    `json:"record_hash,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// Validate 校验审计事件必填字段。
func (e Event) Validate() error {
	if !slices.Contains([]string{OutcomeSuccess, OutcomeDenied, OutcomeFailure}, e.Outcome) {
		return ErrInvalidAuditEvent
	}
	if strings.TrimSpace(e.Action) == "" || strings.TrimSpace(e.TargetKind) == "" || strings.TrimSpace(e.TargetID) == "" {
		return ErrInvalidAuditEvent
	}
	return nil
}

// Query 定义审计事件列表查询条件。
type Query struct {
	ActorID    string
	Outcome    string
	Action     string
	TargetKind string
	From       *time.Time
	To         *time.Time
	Page       int
	PageSize   int
}

// EventStore 定义审计持久化存储接口。
type EventStore interface {
	Ping(ctx context.Context) error
	Insert(ctx context.Context, evt Event) error
	List(ctx context.Context, q Query) ([]Event, int64, error)
}

// PermissionGuard 生成权限校验中间件。
type PermissionGuard func(permission string) httpserver.Middleware

// PostgresAuditStore 是基于 PostgreSQL 的审计存储实现。
type PostgresAuditStore struct {
	pool *pgxpool.Pool
}

// NewPostgresAuditStore 创建 PostgreSQL 审计存储。
func NewPostgresAuditStore(pool *pgxpool.Pool) (*PostgresAuditStore, error) {
	if pool == nil {
		return nil, errors.New("audit: postgres pool is required")
	}
	return &PostgresAuditStore{pool: pool}, nil
}

func (s *PostgresAuditStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *PostgresAuditStore) Insert(ctx context.Context, evt Event) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit.events (
			id, actor_id, actor_kind, outcome, action, target_kind, target_id,
			request_id, reason_code, prev_hash, record_hash, occurred_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
	`, evt.ID, evt.ActorID, evt.ActorKind, evt.Outcome, evt.Action, evt.TargetKind, evt.TargetID,
		evt.RequestID, evt.ReasonCode, evt.PrevHash, evt.RecordHash, evt.OccurredAt)
	return err
}

func (s *PostgresAuditStore) List(ctx context.Context, q Query) ([]Event, int64, error) {
	page := max(q.Page, 1)
	pageSize := q.PageSize
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 20
	}

	var conds []string
	var args []any
	addCond := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(expr, len(args)))
	}
	if v := strings.TrimSpace(q.ActorID); v != "" {
		addCond("actor_id = $%d", v)
	}
	if v := strings.TrimSpace(q.Outcome); v != "" {
		addCond("outcome = $%d", v)
	}
	if v := strings.TrimSpace(q.Action); v != "" {
		addCond("action = $%d", v)
	}
	if v := strings.TrimSpace(q.TargetKind); v != "" {
		addCond("target_kind = $%d", v)
	}
	if q.From != nil {
		addCond("occurred_at >= $%d", q.From.UTC())
	}
	if q.To != nil {
		addCond("occurred_at <= $%d", q.To.UTC())
	}

	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := s.pool.QueryRow(ctx, "SELECT count(1) FROM audit.events"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limitArg := len(args) + 1
	offsetArg := len(args) + 2
	listArgs := append(append([]any(nil), args...), pageSize, (page-1)*pageSize)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, actor_id, actor_kind, outcome, action, target_kind, target_id,
		       request_id, reason_code, prev_hash, record_hash, occurred_at
		FROM audit.events %s
		ORDER BY occurred_at DESC, id DESC
		LIMIT $%d OFFSET $%d
	`, where, limitArg, offsetArg), listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(
			&e.ID, &e.ActorID, &e.ActorKind, &e.Outcome, &e.Action, &e.TargetKind, &e.TargetID,
			&e.RequestID, &e.ReasonCode, &e.PrevHash, &e.RecordHash, &e.OccurredAt,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// Service 实现审计事件记录与查询逻辑。
type Service struct {
	store     EventStore
	publisher event.Publisher
	nowFn     func() time.Time
}

// NewService 创建审计服务（publisher 可选，非 nil 时写入成功后广播事件）。
func NewService(store EventStore, publisher event.Publisher) (*Service, error) {
	if store == nil {
		return nil, errors.New("audit: store is required")
	}
	return &Service{
		store:     store,
		publisher: publisher,
		nowFn:     func() time.Time { return time.Now().UTC() },
	}, nil
}

// Record 落库一条审计事件，并在配置了 event.Publisher 时广播 tenon.audit.recorded。
func (s *Service) Record(ctx context.Context, evt Event) (Event, error) {
	if err := evt.Validate(); err != nil {
		return Event{}, err
	}
	if strings.TrimSpace(evt.ID) == "" {
		id, err := newHexID()
		if err != nil {
			return Event{}, err
		}
		evt.ID = id
	}
	if evt.OccurredAt.IsZero() {
		evt.OccurredAt = s.nowFn()
	}
	if err := s.store.Insert(ctx, evt); err != nil {
		return Event{}, err
	}
	if s.publisher != nil {
		_ = s.publisher.Publish(ctx, event.Envelope{
			ID:         evt.ID,
			EventTopic: TopicAuditRecorded,
			OccurredAt: evt.OccurredAt,
			Payload:    evt,
		})
	}
	return evt, nil
}

// List 分页查询审计事件。
func (s *Service) List(ctx context.Context, q Query) ([]Event, int64, error) {
	return s.store.List(ctx, q)
}

// Options 定义 audit 模块装配参数。
type Options struct {
	Publisher event.Publisher
}

// Module 是受 tenon.App 托管的系统审计模块。
type Module struct {
	svc   *Service
	store EventStore
}

// New 使用 PostgreSQL 连接池显式装配 audit 模块。
func New(pool *pgxpool.Pool, opts Options) (*Module, error) {
	store, err := NewPostgresAuditStore(pool)
	if err != nil {
		return nil, err
	}
	return NewWithStore(store, opts)
}

// NewWithStore 通过自定义存储接口装配模块（便于离线单元测试）。
func NewWithStore(store EventStore, opts Options) (*Module, error) {
	svc, err := NewService(store, opts.Publisher)
	if err != nil {
		return nil, err
	}
	return &Module{svc: svc, store: store}, nil
}

func (m *Module) Name() string                          { return "audit" }
func (m *Module) Init(context.Context) error            { return nil }
func (m *Module) Start(context.Context) error           { return nil }
func (m *Module) Stop(context.Context) error            { return nil }
func (m *Module) HealthCheck(ctx context.Context) error { return m.store.Ping(ctx) }
func (m *Module) Service() *Service                     { return m.svc }

// RegisterRoutes 显式挂载审计查询路由 GET /api/v1/audit/events。
func (m *Module) RegisterRoutes(router httpserver.Router, authMW httpserver.Middleware, requirePerm PermissionGuard) {
	grp := router.Group("/api/v1/audit", authMW)
	if requirePerm != nil {
		grp = grp.Group("", requirePerm("tenon:audit:read"))
	}
	grp.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		pageSize, _ := strconv.Atoi(q.Get("page_size"))

		var fromPtr, toPtr *time.Time
		if raw := strings.TrimSpace(q.Get("from")); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				httpserver.WriteError(w, errx.BadRequest("AUDIT_INVALID_TIME", "from 参数必须为合法的 RFC3339 时间格式"))
				return
			}
			fromPtr = &parsed
		}
		if raw := strings.TrimSpace(q.Get("to")); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				httpserver.WriteError(w, errx.BadRequest("AUDIT_INVALID_TIME", "to 参数必须为合法的 RFC3339 时间格式"))
				return
			}
			toPtr = &parsed
		}

		items, total, err := m.svc.List(r.Context(), Query{
			ActorID:    q.Get("actor_id"),
			Outcome:    q.Get("outcome"),
			Action:     q.Get("action"),
			TargetKind: q.Get("target_kind"),
			From:       fromPtr,
			To:         toPtr,
			Page:       page,
			PageSize:   pageSize,
		})
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		if items == nil {
			items = []Event{}
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"total": total,
			"items": items,
		})
	})
}

func newHexID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
