package identity

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/001_identity.sql
var schemaSQL string

// SchemaSQL 返回 Navicat 兼容的 identity 模块建表 SQL。
func SchemaSQL() string {
	return schemaSQL
}

// Migrate 在目标 PostgreSQL 连接池上幂等执行 identity Schema 建表。
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("identity: postgres pool is required")
	}
	_, err := pool.Exec(ctx, schemaSQL)
	return err
}

// PostgresUserStore 是基于 PostgreSQL（pgx/v5）的权威用户与登录日志存储。
type PostgresUserStore struct {
	pool *pgxpool.Pool
}

// NewPostgresUserStore 创建 PostgreSQL 用户存储。
func NewPostgresUserStore(pool *pgxpool.Pool) (*PostgresUserStore, error) {
	if pool == nil {
		return nil, errors.New("identity: postgres pool is required")
	}
	return &PostgresUserStore{pool: pool}, nil
}

// FindByLogin 按用户名、邮箱（小写）或手机号查找未逻辑删除的用户。
func (s *PostgresUserStore) FindByLogin(ctx context.Context, account string) (User, error) {
	trimmed := strings.TrimSpace(account)
	lower := strings.ToLower(trimmed)
	row := s.pool.QueryRow(ctx, `
		SELECT id, user_id, username, COALESCE(phone, ''), COALESCE(email, ''), display_name,
		       password_hash, status, must_change_password, last_login_at, created_at, updated_at
		FROM identity.users
		WHERE del_flag = 0 AND (username = $1 OR email = $2 OR phone = $1)
		LIMIT 1
	`, trimmed, lower)
	return scanUser(row)
}

// FindByUserID 按业务 user_id 查询未逻辑删除的用户。
func (s *PostgresUserStore) FindByUserID(ctx context.Context, userID string) (User, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, user_id, username, COALESCE(phone, ''), COALESCE(email, ''), display_name,
		       password_hash, status, must_change_password, last_login_at, created_at, updated_at
		FROM identity.users
		WHERE del_flag = 0 AND user_id = $1
		LIMIT 1
	`, strings.TrimSpace(userID))
	return scanUser(row)
}

// CreateUser 写入新用户。
func (s *PostgresUserStore) CreateUser(ctx context.Context, u User) error {
	var phone, email any
	if strings.TrimSpace(u.Phone) != "" {
		phone = strings.TrimSpace(u.Phone)
	}
	if strings.TrimSpace(u.Email) != "" {
		email = strings.ToLower(strings.TrimSpace(u.Email))
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO identity.users (
			id, user_id, username, phone, email, display_name,
			password_hash, status, must_change_password, created_at, updated_at, del_flag
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 0)
	`, u.ID, u.UserID, u.Username, phone, email, u.DisplayName, u.PasswordHash, u.Status, u.MustChangePassword, u.CreatedAt, u.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicateUser
		}
		return err
	}
	return nil
}

// UpdatePassword 更新用户口令哈希。
func (s *PostgresUserStore) UpdatePassword(ctx context.Context, userID, passwordHash string, mustChange bool, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE identity.users
		SET password_hash = $2, must_change_password = $3, updated_at = $4
		WHERE del_flag = 0 AND user_id = $1
	`, userID, passwordHash, mustChange, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

// UpdateLastLogin 更新最近登录时间。
func (s *PostgresUserStore) UpdateLastLogin(ctx context.Context, userID string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE identity.users SET last_login_at = $2, updated_at = $2
		WHERE del_flag = 0 AND user_id = $1
	`, userID, at)
	return err
}

// SetStatus 修改账号启用/禁用状态。
func (s *PostgresUserStore) SetStatus(ctx context.Context, userID, status string, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE identity.users SET status = $2, updated_at = $3
		WHERE del_flag = 0 AND user_id = $1
	`, userID, status, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

// ListUsers 分页查询未逻辑删除的用户列表，支持 keyword（用户名/显示名/邮箱/手机号）与 status 筛选。
func (s *PostgresUserStore) ListUsers(ctx context.Context, q ListUsersQuery) ([]User, int64, error) {
	page := max(q.Page, 1)
	pageSize := q.PageSize
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 20
	}

	conds := []string{"del_flag = 0"}
	var args []any
	addCond := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(expr, len(args)))
	}
	if status := strings.TrimSpace(q.Status); status != "" {
		addCond("status = $%d", status)
	}
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		like := "%" + strings.ToLower(kw) + "%"
		args = append(args, like)
		idx := len(args)
		conds = append(conds, fmt.Sprintf("(lower(username) LIKE $%d OR lower(display_name) LIKE $%d OR lower(COALESCE(email, '')) LIKE $%d OR COALESCE(phone, '') LIKE $%d)", idx, idx, idx, idx))
	}

	where := " WHERE " + strings.Join(conds, " AND ")
	var total int64
	if err := s.pool.QueryRow(ctx, "SELECT count(1) FROM identity.users"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limitArg := len(args) + 1
	offsetArg := len(args) + 2
	listArgs := append(append([]any(nil), args...), pageSize, (page-1)*pageSize)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, user_id, username, COALESCE(phone, ''), COALESCE(email, ''), display_name,
		       password_hash, status, must_change_password, last_login_at, created_at, updated_at
		FROM identity.users %s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d
	`, where, limitArg, offsetArg), listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(
			&u.ID, &u.UserID, &u.Username, &u.Phone, &u.Email, &u.DisplayName,
			&u.PasswordHash, &u.Status, &u.MustChangePassword, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, u)
	}
	return out, total, rows.Err()
}

// UpdateUser 更新用户基本资料与状态。
func (s *PostgresUserStore) UpdateUser(ctx context.Context, u User) error {
	var phone, email any
	if strings.TrimSpace(u.Phone) != "" {
		phone = strings.TrimSpace(u.Phone)
	}
	if strings.TrimSpace(u.Email) != "" {
		email = strings.ToLower(strings.TrimSpace(u.Email))
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE identity.users
		SET display_name = $2, phone = $3, email = $4, status = $5, updated_at = $6
		WHERE del_flag = 0 AND user_id = $1
	`, u.UserID, u.DisplayName, phone, email, u.Status, u.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicateUser
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

// AppendLoginLog 写入一条登录日志。
func (s *PostgresUserStore) AppendLoginLog(ctx context.Context, entry LoginLog) error {
	var userID, sessionID any
	if entry.UserID != "" {
		userID = entry.UserID
	}
	if entry.SessionID != "" {
		sessionID = entry.SessionID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO identity.login_logs (
			id, user_id, login_account, session_id, client_ip, user_agent, outcome, failure_reason, occurred_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, entry.ID, userID, entry.LoginAccount, sessionID, entry.ClientIP, entry.UserAgent, entry.Outcome, entry.FailureReason, entry.OccurredAt)
	return err
}

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(
		&u.ID, &u.UserID, &u.Username, &u.Phone, &u.Email, &u.DisplayName,
		&u.PasswordHash, &u.Status, &u.MustChangePassword, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrUserNotFound
		}
		return User{}, err
	}
	return u, nil
}
