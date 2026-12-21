package authorization

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nexxus-io/tenon/errx"
)

var (
	ErrPermissionDenied      = errx.Forbidden("AUTHZ_PERMISSION_DENIED", "无权执行当前操作")
	ErrAuthPolicyUpdating    = errx.Unavailable("AUTHZ_POLICY_UPDATING", "权限策略同步中，请稍后重试")
	ErrAuthzStoreUnavailable = errx.Unavailable("AUTHZ_STORE_UNAVAILABLE", "授权服务存储不可用")
	ErrRoleNotFound          = errx.NotFound("AUTHZ_ROLE_NOT_FOUND", "角色不存在")
	ErrDuplicateRole         = errx.Conflict("AUTHZ_DUPLICATE_ROLE", "角色编码已存在")
	ErrInvalidPermission     = errx.BadRequest("AUTHZ_INVALID_PERMISSION", "权限点定义不合法")
)

// Role 表示 RBAC 角色实体。
type Role struct {
	ID          string    `json:"id"`
	RoleID      string    `json:"role_id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	IsSystem    bool      `json:"is_system"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// AuthzContext 表示缓存在 Valkey DB0 中的用户授权快照。
type AuthzContext struct {
	Roles         []string `json:"roles"`
	Permissions   []string `json:"permissions"`
	OrgIDs        []string `json:"org_ids"`
	PrimaryOrgID  string   `json:"primary_org_id,omitempty"`
	IsSuperAdmin  bool     `json:"is_super_admin"`
	PolicyVersion int64    `json:"policy_version"`
}

// OrgScopeReader 解耦 authorization 与 organization 的只读组织范围端口。
type OrgScopeReader interface {
	ListUserOrgIDs(ctx context.Context, userID string) (orgIDs []string, primaryOrgID string, err error)
}

// AuthzStore 定义权威 RBAC 持久化存储接口。
type AuthzStore interface {
	SyncPermissions(ctx context.Context, defs []PermissionDefinition, now time.Time) error
	EnsureSuperAdminRole(ctx context.Context, now time.Time) error
	LoadUserRolesAndPermissions(ctx context.Context, userID string) (roles []string, perms []string, err error)
	CreateRole(ctx context.Context, role Role) error
	ListRoles(ctx context.Context) ([]Role, error)
	SetRolePermissions(ctx context.Context, roleID string, permCodes []string, now time.Time) error
	AssignUserRoles(ctx context.Context, userID string, roleIDs []string, now time.Time) error
}

// AuthzCache 定义 Valkey DB0 授权缓存与策略版本同步接口。
type AuthzCache interface {
	EnsureControl(ctx context.Context) error
	GetAuthz(ctx context.Context, userID string) (AuthzContext, int64, bool, error)
	SetAuthz(ctx context.Context, userID string, az AuthzContext) error
	InvalidateUsers(ctx context.Context, userIDs ...string) error
	BumpPolicyVersion(ctx context.Context) (int64, error)
}

// Service 实现 RBAC 运行时权限判定与角色管理逻辑。
type Service struct {
	store    AuthzStore
	cache    AuthzCache
	orgs     OrgScopeReader
	registry *PermissionRegistry
	nowFn    func() time.Time
}

// NewService 创建授权领域服务。
func NewService(store AuthzStore, cache AuthzCache, orgs OrgScopeReader, registry *PermissionRegistry) (*Service, error) {
	if store == nil || cache == nil {
		return nil, errors.New("authorization: store and cache are required")
	}
	if registry == nil {
		registry = NewPermissionRegistry()
	}
	return &Service{
		store:    store,
		cache:    cache,
		orgs:     orgs,
		registry: registry,
		nowFn:    func() time.Time { return time.Now().UTC() },
	}, nil
}

// Start 在启动时同步权限点目录、确保 super_admin 存在并校验 Valkey 控制面。
func (s *Service) Start(ctx context.Context) error {
	now := s.nowFn()
	if err := s.store.EnsureSuperAdminRole(ctx, now); err != nil {
		return err
	}
	if defs := s.registry.Definitions(); len(defs) > 0 {
		if err := s.store.SyncPermissions(ctx, defs, now); err != nil {
			return err
		}
	}
	return s.cache.EnsureControl(ctx)
}

// ResolveAuthz 解析用户授权快照：优先命中 Valkey DB0（不查 PG）；Valkey 不可用或策略更新中绝不降级放行。
func (s *Service) ResolveAuthz(ctx context.Context, userID string) (AuthzContext, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return AuthzContext{}, ErrPermissionDenied
	}

	az, ver, hit, err := s.cache.GetAuthz(ctx, userID)
	if err != nil {
		return AuthzContext{}, err
	}
	if hit {
		return az, nil
	}

	roles, perms, err := s.store.LoadUserRolesAndPermissions(ctx, userID)
	if err != nil {
		return AuthzContext{}, err
	}
	if roles == nil {
		roles = []string{}
	}
	if perms == nil {
		perms = []string{}
	}

	var orgIDs []string
	var primaryOrgID string
	if s.orgs != nil {
		orgIDs, primaryOrgID, err = s.orgs.ListUserOrgIDs(ctx, userID)
		if err != nil {
			return AuthzContext{}, err
		}
	}
	if orgIDs == nil {
		orgIDs = []string{}
	}

	isSuperAdmin := slices.Contains(roles, SuperAdminRoleCode)
	az = AuthzContext{
		Roles:         roles,
		Permissions:   perms,
		OrgIDs:        orgIDs,
		PrimaryOrgID:  primaryOrgID,
		IsSuperAdmin:  isSuperAdmin,
		PolicyVersion: ver,
	}
	if err := s.cache.SetAuthz(ctx, userID, az); err != nil {
		return AuthzContext{}, ErrAuthzStoreUnavailable
	}
	return az, nil
}

// HasPermission 判断用户是否具备指定权限码；super_admin 自动放行。
func (s *Service) HasPermission(ctx context.Context, userID, permission string) (bool, error) {
	az, err := s.ResolveAuthz(ctx, userID)
	if err != nil {
		return false, err
	}
	if az.IsSuperAdmin {
		return true, nil
	}
	return slices.Contains(az.Permissions, permission), nil
}

// CreateRole 创建自定义角色。
func (s *Service) CreateRole(ctx context.Context, code, name, description string) (Role, error) {
	code = strings.TrimSpace(code)
	name = strings.TrimSpace(name)
	if code == "" || name == "" {
		return Role{}, errx.BadRequest("AUTHZ_INVALID_ROLE", "角色编码与名称不能为空")
	}
	id, err := newHexID()
	if err != nil {
		return Role{}, err
	}
	now := s.nowFn()
	role := Role{
		ID:          id,
		RoleID:      "rol_" + id,
		Code:        code,
		Name:        name,
		Description: strings.TrimSpace(description),
		IsSystem:    false,
		Status:      "active",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.CreateRole(ctx, role); err != nil {
		return Role{}, err
	}
	return role, nil
}

// ListRoles 查询所有有效角色。
func (s *Service) ListRoles(ctx context.Context) ([]Role, error) {
	return s.store.ListRoles(ctx)
}

// SetRolePermissions 更新角色权限点并递增全局 policyVersion 使缓存立即热同步。
func (s *Service) SetRolePermissions(ctx context.Context, roleID string, permCodes []string) error {
	if err := s.store.SetRolePermissions(ctx, roleID, permCodes, s.nowFn()); err != nil {
		return err
	}
	_, err := s.cache.BumpPolicyVersion(ctx)
	return err
}

// AssignUserRoles 为用户分配角色并精确失效该用户的授权缓存。
func (s *Service) AssignUserRoles(ctx context.Context, userID string, roleIDs []string) error {
	if err := s.store.AssignUserRoles(ctx, userID, roleIDs, s.nowFn()); err != nil {
		return err
	}
	return s.cache.InvalidateUsers(ctx, userID)
}

// InvalidateUsers 主动失效指定用户的授权缓存（可供 organization 等模块回调）。
func (s *Service) InvalidateUsers(ctx context.Context, userIDs ...string) error {
	return s.cache.InvalidateUsers(ctx, userIDs...)
}

// Permissions 返回当前注册的权限点目录。
func (s *Service) Permissions() []PermissionDefinition {
	return s.registry.Definitions()
}
