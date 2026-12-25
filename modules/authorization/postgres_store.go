package authorization

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/001_authorization.sql
var schemaSQL string

// SchemaSQL 返回 Navicat 兼容的 authz Schema 建表 SQL。
func SchemaSQL() string {
	return schemaSQL
}

// Migrate 在目标 PostgreSQL 连接池上幂等执行 authz Schema 建表。
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("authorization: postgres pool is required")
	}
	_, err := pool.Exec(ctx, schemaSQL)
	return err
}

// PostgresAuthzStore 是基于 PostgreSQL authz Schema 的权威 RBAC 存储。
type PostgresAuthzStore struct {
	pool *pgxpool.Pool
}

// NewPostgresAuthzStore 创建 PostgreSQL RBAC 存储。
func NewPostgresAuthzStore(pool *pgxpool.Pool) (*PostgresAuthzStore, error) {
	if pool == nil {
		return nil, errors.New("authorization: postgres pool is required")
	}
	return &PostgresAuthzStore{pool: pool}, nil
}

// SyncPermissions 幂等同步权限点注册表到 authz.permissions。
func (s *PostgresAuthzStore) SyncPermissions(ctx context.Context, defs []PermissionDefinition, now time.Time) error {
	for _, d := range defs {
		id, err := newHexID()
		if err != nil {
			return err
		}
		_, err = s.pool.Exec(ctx, `
			INSERT INTO authz.permissions (id, code, module, perm_type, name, description, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
			ON CONFLICT (code) DO UPDATE SET
				module = EXCLUDED.module,
				perm_type = EXCLUDED.perm_type,
				name = EXCLUDED.name,
				description = EXCLUDED.description,
				updated_at = EXCLUDED.updated_at
		`, id, d.Code, d.Module, d.PermType, d.Name, d.Description, now)
		if err != nil {
			return err
		}
	}
	return nil
}

// EnsureSuperAdminRole 幂等确保内置 super_admin 系统角色存在。
func (s *PostgresAuthzStore) EnsureSuperAdminRole(ctx context.Context, now time.Time) error {
	id, err := newHexID()
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO authz.roles (id, role_id, code, name, description, is_system, status, created_at, updated_at, del_flag)
		VALUES ($1, $2, $3, '超级管理员', '系统内置超级管理员角色，拥有全量权限', TRUE, 'active', $4, $4, 0)
		ON CONFLICT (code) DO NOTHING
	`, id, "rol_"+id, SuperAdminRoleCode, now)
	return err
}

// LoadUserRolesAndPermissions 从 PostgreSQL 加载用户的启用角色编码与权限点集合。
func (s *PostgresAuthzStore) LoadUserRolesAndPermissions(ctx context.Context, userID string) ([]string, []string, error) {
	roleRows, err := s.pool.Query(ctx, `
		SELECT r.code
		FROM authz.user_roles ur
		JOIN authz.roles r ON r.role_id = ur.role_id
		WHERE ur.user_id = $1 AND ur.del_flag = 0 AND r.del_flag = 0 AND r.status = 'active'
		ORDER BY r.code
	`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer roleRows.Close()

	var roles []string
	for roleRows.Next() {
		var code string
		if err := roleRows.Scan(&code); err != nil {
			return nil, nil, err
		}
		roles = append(roles, code)
	}
	if err := roleRows.Err(); err != nil {
		return nil, nil, err
	}

	permRows, err := s.pool.Query(ctx, `
		SELECT DISTINCT rp.permission_code
		FROM authz.user_roles ur
		JOIN authz.roles r ON r.role_id = ur.role_id
		JOIN authz.role_permissions rp ON rp.role_id = r.role_id
		WHERE ur.user_id = $1 AND ur.del_flag = 0 AND r.del_flag = 0 AND r.status = 'active'
		ORDER BY rp.permission_code
	`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer permRows.Close()

	var perms []string
	for permRows.Next() {
		var code string
		if err := permRows.Scan(&code); err != nil {
			return nil, nil, err
		}
		perms = append(perms, code)
	}
	return roles, perms, permRows.Err()
}

// CreateRole 新增角色。
func (s *PostgresAuthzStore) CreateRole(ctx context.Context, role Role) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO authz.roles (id, role_id, code, name, description, is_system, status, created_at, updated_at, del_flag)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0)
	`, role.ID, role.RoleID, role.Code, role.Name, role.Description, role.IsSystem, role.Status, role.CreatedAt, role.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicateRole
		}
		return err
	}
	return nil
}

// ListRoles 查询未逻辑删除的角色列表。
func (s *PostgresAuthzStore) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, role_id, code, name, description, is_system, status, created_at, updated_at
		FROM authz.roles
		WHERE del_flag = 0
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.RoleID, &r.Code, &r.Name, &r.Description, &r.IsSystem, &r.Status, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRoleByID 按 role_id 查询有效角色。
func (s *PostgresAuthzStore) GetRoleByID(ctx context.Context, roleID string) (Role, error) {
	var r Role
	err := s.pool.QueryRow(ctx, `
		SELECT id, role_id, code, name, description, is_system, status, created_at, updated_at
		FROM authz.roles
		WHERE role_id = $1 AND del_flag = 0
	`, roleID).Scan(&r.ID, &r.RoleID, &r.Code, &r.Name, &r.Description, &r.IsSystem, &r.Status, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Role{}, ErrRoleNotFound
		}
		return Role{}, err
	}
	return r, nil
}

// UpdateRole 更新自定义角色的名称与描述。
func (s *PostgresAuthzStore) UpdateRole(ctx context.Context, role Role) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE authz.roles
		SET name = $2, description = $3, updated_at = $4
		WHERE role_id = $1 AND del_flag = 0
	`, role.RoleID, role.Name, role.Description, role.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRoleNotFound
	}
	return nil
}

// DeleteRole 逻辑删除自定义角色并清理角色权限关联与用户角色绑定（内置 is_system=true 角色硬保护禁止删除）。
func (s *PostgresAuthzStore) DeleteRole(ctx context.Context, roleID string, updatedAt time.Time) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var isSystem bool
	if err := tx.QueryRow(ctx, `SELECT is_system FROM authz.roles WHERE role_id = $1 AND del_flag = 0`, roleID).Scan(&isSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoleNotFound
		}
		return err
	}
	if isSystem {
		return ErrSystemRoleProtected
	}

	if _, err := tx.Exec(ctx, `DELETE FROM authz.role_permissions WHERE role_id = $1`, roleID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE authz.user_roles SET del_flag = 1, updated_at = $2 WHERE role_id = $1 AND del_flag = 0`, roleID, updatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE authz.roles SET del_flag = 1, updated_at = $2 WHERE role_id = $1 AND del_flag = 0`, roleID, updatedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ListRolePermissions 查询指定角色已分配的权限码列表。
func (s *PostgresAuthzStore) ListRolePermissions(ctx context.Context, roleID string) ([]string, error) {
	var exists int
	if err := s.pool.QueryRow(ctx, `SELECT 1 FROM authz.roles WHERE role_id = $1 AND del_flag = 0`, roleID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrRoleNotFound
		}
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT permission_code FROM authz.role_permissions
		WHERE role_id = $1
		ORDER BY permission_code ASC
	`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var perms []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		perms = append(perms, code)
	}
	return perms, rows.Err()
}

// SetRolePermissions 全量覆盖角色权限绑定。
func (s *PostgresAuthzStore) SetRolePermissions(ctx context.Context, roleID string, permCodes []string, now time.Time) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM authz.roles WHERE role_id = $1 AND del_flag = 0`, roleID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoleNotFound
		}
		return err
	}

	if _, err := tx.Exec(ctx, `DELETE FROM authz.role_permissions WHERE role_id = $1`, roleID); err != nil {
		return err
	}
	for _, code := range permCodes {
		if trimmed := strings.TrimSpace(code); trimmed != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO authz.role_permissions (role_id, permission_code, created_at)
				VALUES ($1, $2, $3) ON CONFLICT DO NOTHING
			`, roleID, trimmed, now); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// AssignUserRoles 全量覆盖用户角色绑定。
func (s *PostgresAuthzStore) AssignUserRoles(ctx context.Context, userID string, roleIDs []string, now time.Time) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `UPDATE authz.user_roles SET del_flag = 1, updated_at = $2 WHERE user_id = $1 AND del_flag = 0`, userID, now); err != nil {
		return err
	}
	for _, roleID := range roleIDs {
		trimmed := strings.TrimSpace(roleID)
		if trimmed == "" {
			continue
		}
		id, err := newHexID()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO authz.user_roles (id, user_id, role_id, scope_type, created_at, updated_at, del_flag)
			VALUES ($1, $2, $3, 'global', $4, $4, 0)
		`, id, userID, trimmed, now); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func newHexID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
