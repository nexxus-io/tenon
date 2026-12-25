package organization

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/001_organization.sql
var schemaSQL string

// SchemaSQL 返回 Navicat 兼容的 organization Schema 建表 SQL。
func SchemaSQL() string {
	return schemaSQL
}

// Migrate 在目标 PostgreSQL 连接池上幂等执行 organization Schema 建表。
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("organization: postgres pool is required")
	}
	_, err := pool.Exec(ctx, schemaSQL)
	return err
}

// PostgresOrgStore 是基于 PostgreSQL 的权威组织与成员归属存储。
type PostgresOrgStore struct {
	pool *pgxpool.Pool
}

// NewPostgresOrgStore 创建 PostgreSQL 组织存储。
func NewPostgresOrgStore(pool *pgxpool.Pool) (*PostgresOrgStore, error) {
	if pool == nil {
		return nil, errors.New("organization: postgres pool is required")
	}
	return &PostgresOrgStore{pool: pool}, nil
}

// Ping 校验数据库连接健康。
func (s *PostgresOrgStore) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// CreateOrg 新增组织节点。
func (s *PostgresOrgStore) CreateOrg(ctx context.Context, org Organization) error {
	var parentID any
	if org.ParentID != "" {
		parentID = org.ParentID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO organization.organizations (
			id, org_id, parent_id, path, level, code, name, org_type, sort_order, status, created_at, updated_at, del_flag
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 0)
	`, org.ID, org.OrgID, parentID, org.Path, org.Level, org.Code, org.Name, org.OrgType, org.SortOrder, org.Status, org.CreatedAt, org.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicateCode
		}
		return err
	}
	return nil
}

// GetOrgByID 按主键 ID 查询有效组织。
func (s *PostgresOrgStore) GetOrgByID(ctx context.Context, id string) (Organization, error) {
	return scanOrg(s.pool.QueryRow(ctx, `
		SELECT id, org_id, COALESCE(parent_id, ''), path, level, code, name, org_type, sort_order, status, created_at, updated_at
		FROM organization.organizations
		WHERE id = $1 AND del_flag = 0
	`, id))
}

// GetOrgByOrgID 按业务 org_id 查询有效组织。
func (s *PostgresOrgStore) GetOrgByOrgID(ctx context.Context, orgID string) (Organization, error) {
	return scanOrg(s.pool.QueryRow(ctx, `
		SELECT id, org_id, COALESCE(parent_id, ''), path, level, code, name, org_type, sort_order, status, created_at, updated_at
		FROM organization.organizations
		WHERE org_id = $1 AND del_flag = 0
	`, orgID))
}

// ListOrgs 列出所有有效组织节点。
func (s *PostgresOrgStore) ListOrgs(ctx context.Context) ([]Organization, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, org_id, COALESCE(parent_id, ''), path, level, code, name, org_type, sort_order, status, created_at, updated_at
		FROM organization.organizations
		WHERE del_flag = 0
		ORDER BY level ASC, sort_order ASC, created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Organization
	for rows.Next() {
		var o Organization
		if err := rows.Scan(&o.ID, &o.OrgID, &o.ParentID, &o.Path, &o.Level, &o.Code, &o.Name, &o.OrgType, &o.SortOrder, &o.Status, &o.CreatedAt, &o.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListSubtreeOrgIDs 按物化路径前缀查询包含自身在内的全部子树 org_id。
func (s *PostgresOrgStore) ListSubtreeOrgIDs(ctx context.Context, pathPrefix string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT org_id FROM organization.organizations
		WHERE del_flag = 0 AND path LIKE $1 || '%'
		ORDER BY level ASC, sort_order ASC
	`, pathPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// UpdateOrgSubtree 更新组织节点及其所有后代节点的物化路径与层级。
func (s *PostgresOrgStore) UpdateOrgSubtree(ctx context.Context, org Organization, oldPath string, levelDelta int) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var parentID any
	if org.ParentID != "" {
		parentID = org.ParentID
	}
	if _, err := tx.Exec(ctx, `
		UPDATE organization.organizations
		SET parent_id = $2, path = $3, level = $4, name = $5, org_type = $6, sort_order = $7, status = $8, updated_at = $9
		WHERE id = $1 AND del_flag = 0
	`, org.ID, parentID, org.Path, org.Level, org.Name, org.OrgType, org.SortOrder, org.Status, org.UpdatedAt); err != nil {
		return err
	}

	if oldPath != org.Path {
		if _, err := tx.Exec(ctx, `
			UPDATE organization.organizations
			SET path = $2 || substr(path, length($1) + 1),
			    level = level + $3,
			    updated_at = $4
			WHERE del_flag = 0 AND id <> $5 AND path LIKE $1 || '%'
		`, oldPath, org.Path, levelDelta, org.UpdatedAt, org.ID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// CountChildren 统计有效直接子节点数量。
func (s *PostgresOrgStore) CountChildren(ctx context.Context, id string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(1) FROM organization.organizations WHERE parent_id = $1 AND del_flag = 0`, id).Scan(&n)
	return n, err
}

// CountMembers 统计组织下有效成员数量。
func (s *PostgresOrgStore) CountMembers(ctx context.Context, orgID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(1) FROM organization.user_organizations WHERE org_id = $1 AND del_flag = 0`, orgID).Scan(&n)
	return n, err
}

// SoftDeleteOrg 逻辑删除组织节点。
func (s *PostgresOrgStore) SoftDeleteOrg(ctx context.Context, id string, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE organization.organizations SET del_flag = 1, updated_at = $2 WHERE id = $1 AND del_flag = 0`, id, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrOrganizationNotFound
	}
	return nil
}

// AddMembership 为用户绑定组织归属；若 isPrimary 为 true 则原子清除该用户其他主组织标记。
func (s *PostgresOrgStore) AddMembership(ctx context.Context, m Membership) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if m.IsPrimary {
		if _, err := tx.Exec(ctx, `
			UPDATE organization.user_organizations
			SET is_primary = FALSE, updated_at = $2
			WHERE user_id = $1 AND del_flag = 0 AND is_primary = TRUE
		`, m.UserID, m.UpdatedAt); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO organization.user_organizations (id, user_id, org_id, is_primary, created_at, updated_at, del_flag)
		VALUES ($1, $2, $3, $4, $5, $6, 0)
	`, m.ID, m.UserID, m.OrgID, m.IsPrimary, m.CreatedAt, m.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicateMembership
		}
		return err
	}
	return tx.Commit(ctx)
}

// RemoveMembership 逻辑移除用户的组织归属。
func (s *PostgresOrgStore) RemoveMembership(ctx context.Context, userID, orgID string, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE organization.user_organizations
		SET del_flag = 1, is_primary = FALSE, updated_at = $3
		WHERE user_id = $1 AND org_id = $2 AND del_flag = 0
	`, userID, orgID, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMembershipNotFound
	}
	return nil
}

// ListUserMemberships 查询用户的全部有效组织归属。
func (s *PostgresOrgStore) ListUserMemberships(ctx context.Context, userID string) ([]Membership, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, org_id, is_primary, created_at, updated_at
		FROM organization.user_organizations
		WHERE user_id = $1 AND del_flag = 0
		ORDER BY is_primary DESC, created_at ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Membership
	for rows.Next() {
		var m Membership
		if err := rows.Scan(&m.ID, &m.UserID, &m.OrgID, &m.IsPrimary, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListOrgMembers 查询指定组织下的全部有效成员归属记录。
func (s *PostgresOrgStore) ListOrgMembers(ctx context.Context, orgID string) ([]Membership, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, org_id, is_primary, created_at, updated_at
		FROM organization.user_organizations
		WHERE org_id = $1 AND del_flag = 0
		ORDER BY is_primary DESC, created_at ASC
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Membership
	for rows.Next() {
		var m Membership
		if err := rows.Scan(&m.ID, &m.UserID, &m.OrgID, &m.IsPrimary, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanOrg(row pgx.Row) (Organization, error) {
	var o Organization
	err := row.Scan(&o.ID, &o.OrgID, &o.ParentID, &o.Path, &o.Level, &o.Code, &o.Name, &o.OrgType, &o.SortOrder, &o.Status, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Organization{}, ErrOrganizationNotFound
		}
		return Organization{}, err
	}
	return o, nil
}

func newHexID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
