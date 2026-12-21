package authorization

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// SuperAdminRoleCode 内置超级管理员角色编码，拥有全量权限。
	SuperAdminRoleCode = "super_admin"
)

var (
	permCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*:[a-z][a-z0-9_-]*:[a-z][a-z0-9_-]*$`)
	modulePattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
)

// PermissionDefinition 定义单个受管权限点元数据。
type PermissionDefinition struct {
	Code        string `json:"code"`
	Module      string `json:"module"`
	PermType    string `json:"perm_type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// PermissionRegistry 收集并校验来自 Tenon 及上层业务模块声明的权限点，拒绝硬编码业务权限。
type PermissionRegistry struct {
	defs map[string]PermissionDefinition
}

// NewPermissionRegistry 创建权限点注册表。
func NewPermissionRegistry() *PermissionRegistry {
	return &PermissionRegistry{defs: make(map[string]PermissionDefinition)}
}

// Register 注册并校验一个或多个权限点，非法或重名立即 Fail-Fast 报错。
func (r *PermissionRegistry) Register(defs ...PermissionDefinition) error {
	for _, d := range defs {
		if !permCodePattern.MatchString(d.Code) {
			return fmt.Errorf("%w: invalid code %q", ErrInvalidPermission, d.Code)
		}
		if !modulePattern.MatchString(d.Module) {
			return fmt.Errorf("%w: invalid module %q", ErrInvalidPermission, d.Module)
		}
		switch d.PermType {
		case "api", "menu", "button":
		default:
			return fmt.Errorf("%w: invalid perm_type %q", ErrInvalidPermission, d.PermType)
		}
		if strings.TrimSpace(d.Name) == "" || len(d.Name) > 128 {
			return fmt.Errorf("%w: invalid name for %q", ErrInvalidPermission, d.Code)
		}
		if _, exists := r.defs[d.Code]; exists {
			return fmt.Errorf("%w: duplicate code %q", ErrInvalidPermission, d.Code)
		}
		r.defs[d.Code] = d
	}
	return nil
}

// Definitions 返回按权限码字典序排列的全部已注册权限点。
func (r *PermissionRegistry) Definitions() []PermissionDefinition {
	out := make([]PermissionDefinition, 0, len(r.defs))
	for _, d := range r.defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out
}

// AdminPermissions 返回授权模块内置的管理权限点（统一 tenon: 前缀）。
func AdminPermissions() []PermissionDefinition {
	return []PermissionDefinition{
		{Code: "tenon:role:read", Module: "authorization", PermType: "api", Name: "查看角色列表"},
		{Code: "tenon:role:create", Module: "authorization", PermType: "api", Name: "新增角色"},
		{Code: "tenon:role:update", Module: "authorization", PermType: "api", Name: "编辑角色与配置权限"},
		{Code: "tenon:role:delete", Module: "authorization", PermType: "api", Name: "删除角色"},
		{Code: "tenon:permission:read", Module: "authorization", PermType: "api", Name: "查看权限点目录"},
		{Code: "tenon:user-role:assign", Module: "authorization", PermType: "api", Name: "分配用户角色"},
	}
}
