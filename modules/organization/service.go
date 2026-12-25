package organization

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nexxus-io/tenon/errx"
)

var (
	ErrInvalidOrganization  = errx.BadRequest("ORG_INVALID", "组织参数不合法")
	ErrOrganizationNotFound = errx.NotFound("ORG_NOT_FOUND", "组织不存在")
	ErrParentNotFound       = errx.NotFound("ORG_PARENT_NOT_FOUND", "父级组织不存在")
	ErrCycleDetected        = errx.Conflict("ORG_CYCLE_DETECTED", "非法移动：不能将组织移动到自身或子孙节点下")
	ErrHasChildren          = errx.Conflict("ORG_HAS_CHILDREN", "该组织存在下级子节点，无法删除")
	ErrHasMembers           = errx.Conflict("ORG_HAS_MEMBERS", "该组织存在关联成员，无法删除")
	ErrDuplicateCode        = errx.Conflict("ORG_DUPLICATE_CODE", "组织编码已存在")
	ErrDuplicateMembership  = errx.Conflict("ORG_DUPLICATE_MEMBERSHIP", "用户已归属于该组织")
	ErrMembershipNotFound   = errx.NotFound("ORG_MEMBERSHIP_NOT_FOUND", "用户组织归属关系不存在")
)

// Organization 表示统一组织树节点。
type Organization struct {
	ID        string    `json:"id"`
	OrgID     string    `json:"org_id"`
	ParentID  string    `json:"parent_id,omitempty"`
	Path      string    `json:"path"`
	Level     int       `json:"level"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	OrgType   string    `json:"org_type"`
	SortOrder int       `json:"sort_order"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TreeNode 表示带子节点的组织树视图。
type TreeNode struct {
	Organization
	Children []*TreeNode `json:"children,omitempty"`
}

// Membership 表示用户与组织的归属关系。
type Membership struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	OrgID     string    `json:"org_id"`
	IsPrimary bool      `json:"is_primary"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CreateInput 定义创建组织的输入参数。
type CreateInput struct {
	ParentID  string `json:"parent_id"`
	Code      string `json:"code"`
	Name      string `json:"name"`
	OrgType   string `json:"org_type"`
	SortOrder int    `json:"sort_order"`
}

// UpdateInput 定义更新/移动组织的输入参数。
type UpdateInput struct {
	ParentID  *string `json:"parent_id,omitempty"`
	Name      *string `json:"name,omitempty"`
	OrgType   *string `json:"org_type,omitempty"`
	SortOrder *int    `json:"sort_order,omitempty"`
	Status    *string `json:"status,omitempty"`
}

// AuthzInvalidator 解耦 organization 与 authorization 的缓存失效回调端口。
type AuthzInvalidator interface {
	InvalidateUsers(ctx context.Context, userIDs ...string) error
}

// OrgMember 表示组织成员列表视图项。
type OrgMember struct {
	UserID    string    `json:"user_id"`
	IsPrimary bool      `json:"is_primary"`
	JoinedAt  time.Time `json:"joined_at"`
}

// OrgStore 定义组织与归属关系的持久化存储接口。
type OrgStore interface {
	Ping(ctx context.Context) error
	CreateOrg(ctx context.Context, org Organization) error
	GetOrgByID(ctx context.Context, id string) (Organization, error)
	GetOrgByOrgID(ctx context.Context, orgID string) (Organization, error)
	ListOrgs(ctx context.Context) ([]Organization, error)
	ListSubtreeOrgIDs(ctx context.Context, pathPrefix string) ([]string, error)
	UpdateOrgSubtree(ctx context.Context, org Organization, oldPath string, levelDelta int) error
	CountChildren(ctx context.Context, id string) (int, error)
	CountMembers(ctx context.Context, orgID string) (int, error)
	SoftDeleteOrg(ctx context.Context, id string, updatedAt time.Time) error
	AddMembership(ctx context.Context, m Membership) error
	RemoveMembership(ctx context.Context, userID, orgID string, updatedAt time.Time) error
	ListUserMemberships(ctx context.Context, userID string) ([]Membership, error)
	ListOrgMembers(ctx context.Context, orgID string) ([]Membership, error)
}

// Service 实现统一组织树与多组织归属的核心业务逻辑。
type Service struct {
	store      OrgStore
	invalidator AuthzInvalidator
	nowFn      func() time.Time
}

// NewService 创建组织领域服务。
func NewService(store OrgStore, invalidator AuthzInvalidator) (*Service, error) {
	if store == nil {
		return nil, errors.New("organization: store is required")
	}
	return &Service{
		store:       store,
		invalidator: invalidator,
		nowFn:       func() time.Time { return time.Now().UTC() },
	}, nil
}

// Create 创建组织节点并计算物化路径。
func (s *Service) Create(ctx context.Context, in CreateInput) (Organization, error) {
	code := strings.TrimSpace(in.Code)
	name := strings.TrimSpace(in.Name)
	orgType := strings.TrimSpace(in.OrgType)
	if code == "" || name == "" {
		return Organization{}, ErrInvalidOrganization
	}
	if orgType == "" {
		orgType = "department"
	}

	id, err := newHexID()
	if err != nil {
		return Organization{}, err
	}

	parentID := strings.TrimSpace(in.ParentID)
	path := "/" + id + "/"
	level := 1
	if parentID != "" {
		parent, err := s.store.GetOrgByID(ctx, parentID)
		if err != nil {
			if errors.Is(err, ErrOrganizationNotFound) {
				return Organization{}, ErrParentNotFound
			}
			return Organization{}, err
		}
		path = parent.Path + id + "/"
		level = parent.Level + 1
	}

	now := s.nowFn()
	org := Organization{
		ID:        id,
		OrgID:     "org_" + id,
		ParentID:  parentID,
		Path:      path,
		Level:     level,
		Code:      code,
		Name:      name,
		OrgType:   orgType,
		SortOrder: in.SortOrder,
		Status:    "active",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.CreateOrg(ctx, org); err != nil {
		return Organization{}, err
	}
	return org, nil
}

// Update 更新组织属性或调整父节点（内置物化路径防成环校验）。
func (s *Service) Update(ctx context.Context, id string, in UpdateInput) (Organization, error) {
	org, err := s.store.GetOrgByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return Organization{}, err
	}

	oldPath := org.Path
	levelDelta := 0

	if in.ParentID != nil {
		newParentID := strings.TrimSpace(*in.ParentID)
		if newParentID != org.ParentID {
			if newParentID == org.ID {
				return Organization{}, ErrCycleDetected
			}
			if newParentID == "" {
				org.ParentID = ""
				org.Path = "/" + org.ID + "/"
				levelDelta = 1 - org.Level
				org.Level = 1
			} else {
				parent, err := s.store.GetOrgByID(ctx, newParentID)
				if err != nil {
					if errors.Is(err, ErrOrganizationNotFound) {
						return Organization{}, ErrParentNotFound
					}
					return Organization{}, err
				}
				// 目标父节点位于当前节点的子树中，会形成环
				if strings.HasPrefix(parent.Path, oldPath) {
					return Organization{}, ErrCycleDetected
				}
				org.ParentID = parent.ID
				org.Path = parent.Path + org.ID + "/"
				newLevel := parent.Level + 1
				levelDelta = newLevel - org.Level
				org.Level = newLevel
			}
		}
	}

	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			return Organization{}, ErrInvalidOrganization
		}
		org.Name = trimmed
	}
	if in.OrgType != nil {
		if trimmed := strings.TrimSpace(*in.OrgType); trimmed != "" {
			org.OrgType = trimmed
		}
	}
	if in.SortOrder != nil {
		org.SortOrder = *in.SortOrder
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "disabled" {
			return Organization{}, ErrInvalidOrganization
		}
		org.Status = *in.Status
	}
	org.UpdatedAt = s.nowFn()

	if err := s.store.UpdateOrgSubtree(ctx, org, oldPath, levelDelta); err != nil {
		return Organization{}, err
	}
	return org, nil
}

// Delete 逻辑删除组织节点（存在下级子节点或成员时禁止删除）。
func (s *Service) Delete(ctx context.Context, id string) error {
	org, err := s.store.GetOrgByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	children, err := s.store.CountChildren(ctx, org.ID)
	if err != nil {
		return err
	}
	if children > 0 {
		return ErrHasChildren
	}
	members, err := s.store.CountMembers(ctx, org.OrgID)
	if err != nil {
		return err
	}
	if members > 0 {
		return ErrHasMembers
	}
	return s.store.SoftDeleteOrg(ctx, org.ID, s.nowFn())
}

// ListTree 构建完整的嵌套组织架构树。
func (s *Service) ListTree(ctx context.Context) ([]*TreeNode, error) {
	orgs, err := s.store.ListOrgs(ctx)
	if err != nil {
		return nil, err
	}
	nodes := make(map[string]*TreeNode, len(orgs))
	for _, o := range orgs {
		nodes[o.ID] = &TreeNode{Organization: o}
	}
	var roots []*TreeNode
	for _, o := range orgs {
		node := nodes[o.ID]
		if o.ParentID == "" {
			roots = append(roots, node)
			continue
		}
		if parent, ok := nodes[o.ParentID]; ok {
			parent.Children = append(parent.Children, node)
		} else {
			roots = append(roots, node)
		}
	}
	return roots, nil
}

// ListSubtreeOrgIDs 查询指定组织（按 org_id）及其全部子孙节点的 org_id 列表。
func (s *Service) ListSubtreeOrgIDs(ctx context.Context, rootOrgID string) ([]string, error) {
	root, err := s.store.GetOrgByOrgID(ctx, strings.TrimSpace(rootOrgID))
	if err != nil {
		return nil, err
	}
	return s.store.ListSubtreeOrgIDs(ctx, root.Path)
}

// AddMembership 为用户添加组织归属，并通知授权模块失效该用户缓存。
func (s *Service) AddMembership(ctx context.Context, userID, orgID string, isPrimary bool) (Membership, error) {
	userID = strings.TrimSpace(userID)
	orgID = strings.TrimSpace(orgID)
	if userID == "" || orgID == "" {
		return Membership{}, ErrInvalidOrganization
	}
	if _, err := s.store.GetOrgByOrgID(ctx, orgID); err != nil {
		return Membership{}, err
	}
	id, err := newHexID()
	if err != nil {
		return Membership{}, err
	}
	now := s.nowFn()
	m := Membership{
		ID:        id,
		UserID:    userID,
		OrgID:     orgID,
		IsPrimary: isPrimary,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.AddMembership(ctx, m); err != nil {
		return Membership{}, err
	}
	if s.invalidator != nil {
		_ = s.invalidator.InvalidateUsers(ctx, userID)
	}
	return m, nil
}

// RemoveMembership 移除用户的组织归属并失效授权缓存。
func (s *Service) RemoveMembership(ctx context.Context, userID, orgID string) error {
	if err := s.store.RemoveMembership(ctx, strings.TrimSpace(userID), strings.TrimSpace(orgID), s.nowFn()); err != nil {
		return err
	}
	if s.invalidator != nil {
		_ = s.invalidator.InvalidateUsers(ctx, userID)
	}
	return nil
}

// ListUserOrgIDs 返回用户归属的全部 org_id 与主组织 ID（直接满足 authorization.OrgScopeReader 契约）。
func (s *Service) ListUserOrgIDs(ctx context.Context, userID string) ([]string, string, error) {
	memberships, err := s.store.ListUserMemberships(ctx, strings.TrimSpace(userID))
	if err != nil {
		return nil, "", err
	}
	orgIDs := make([]string, 0, len(memberships))
	var primaryOrgID string
	for _, m := range memberships {
		orgIDs = append(orgIDs, m.OrgID)
		if m.IsPrimary && primaryOrgID == "" {
			primaryOrgID = m.OrgID
		}
	}
	return orgIDs, primaryOrgID, nil
}

// ListMembers 查询指定组织（支持传入 org_id）下的有效成员列表。
func (s *Service) ListMembers(ctx context.Context, orgID string) ([]OrgMember, error) {
	trimmed := strings.TrimSpace(orgID)
	if trimmed == "" {
		return nil, ErrInvalidOrganization
	}
	if _, err := s.store.GetOrgByOrgID(ctx, trimmed); err != nil {
		return nil, err
	}
	memberships, err := s.store.ListOrgMembers(ctx, trimmed)
	if err != nil {
		return nil, err
	}
	out := make([]OrgMember, 0, len(memberships))
	for _, m := range memberships {
		out = append(out, OrgMember{
			UserID:    m.UserID,
			IsPrimary: m.IsPrimary,
			JoinedAt:  m.CreatedAt,
		})
	}
	return out, nil
}
