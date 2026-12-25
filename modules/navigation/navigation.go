// Package navigation 提供 Tenon 的动态菜单树编排与按权限裁剪的 /api/v1/navigation/menus/me 业务域模块。
package navigation

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nexxus-io/tenon/errx"
	"github.com/nexxus-io/tenon/httpserver"
)

//go:embed sql/001_navigation.sql
var schemaSQL string

// SchemaSQL 返回 Navicat 兼容的 navigation Schema 建表 SQL。
func SchemaSQL() string { return schemaSQL }

// Migrate 在目标 PostgreSQL 连接池上幂等执行 navigation Schema 建表。
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("navigation: postgres pool is required")
	}
	_, err := pool.Exec(ctx, schemaSQL)
	return err
}

var (
	ErrInvalidMenu    = errx.BadRequest("NAV_INVALID_MENU", "菜单参数不合法")
	ErrMenuNotFound   = errx.NotFound("NAV_MENU_NOT_FOUND", "菜单不存在")
	ErrParentNotFound = errx.NotFound("NAV_PARENT_NOT_FOUND", "父级菜单不存在")
	ErrCycleDetected  = errx.Conflict("NAV_CYCLE_DETECTED", "非法移动：不能将菜单移动到自身或子孙节点下")
	ErrHasChildren    = errx.Conflict("NAV_HAS_CHILDREN", "该菜单存在子菜单，无法删除")
)

// Menu 表示菜单/目录/按钮/外链节点实体。
type Menu struct {
	ID             string    `json:"id"`
	MenuID         string    `json:"menu_id"`
	ParentID       string    `json:"parent_id,omitempty"`
	Path           string    `json:"path"`
	Level          int       `json:"level"`
	Name           string    `json:"name"`
	MenuType       string    `json:"menu_type"`
	RoutePath      string    `json:"route_path,omitempty"`
	Component      string    `json:"component,omitempty"`
	Icon           string    `json:"icon,omitempty"`
	PermissionCode string    `json:"permission_code,omitempty"`
	SortOrder      int       `json:"sort_order"`
	Visible        bool      `json:"visible"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MenuNode 表示嵌套树形菜单视图。
type MenuNode struct {
	Menu
	Children []*MenuNode `json:"children,omitempty"`
}

// CreateMenuInput 定义创建菜单输入参数。
type CreateMenuInput struct {
	ParentID       string `json:"parent_id"`
	Name           string `json:"name"`
	MenuType       string `json:"menu_type"`
	RoutePath      string `json:"route_path"`
	Component      string `json:"component"`
	Icon           string `json:"icon"`
	PermissionCode string `json:"permission_code"`
	SortOrder      int    `json:"sort_order"`
	Visible        *bool  `json:"visible,omitempty"`
}

// UpdateMenuInput 定义编辑/移动菜单的输入参数。
type UpdateMenuInput struct {
	ParentID       *string `json:"parent_id,omitempty"`
	Name           *string `json:"name,omitempty"`
	MenuType       *string `json:"menu_type,omitempty"`
	RoutePath      *string `json:"route_path,omitempty"`
	Component      *string `json:"component,omitempty"`
	Icon           *string `json:"icon,omitempty"`
	PermissionCode *string `json:"permission_code,omitempty"`
	SortOrder      *int    `json:"sort_order,omitempty"`
	Visible        *bool   `json:"visible,omitempty"`
	Status         *string `json:"status,omitempty"`
}

// PermissionResolver 解耦 navigation 与 authorization 的用户权限解析端口。
type PermissionResolver interface {
	ResolveUserPermissions(ctx context.Context, userID string) (permissions []string, isSuperAdmin bool, err error)
}

// UserIDExtractor 提取当前登录用户 ID。
type UserIDExtractor func(ctx context.Context) (string, bool)

// PermissionGuard 生成管理接口权限校验中间件。
type PermissionGuard func(permission string) httpserver.Middleware

// MenuStore 定义菜单持久化存储接口。
type MenuStore interface {
	Ping(ctx context.Context) error
	CreateMenu(ctx context.Context, m Menu) error
	GetMenuByID(ctx context.Context, id string) (Menu, error)
	ListMenus(ctx context.Context) ([]Menu, error)
	UpdateMenuSubtree(ctx context.Context, m Menu, oldPath string, levelDelta int) error
	CountChildren(ctx context.Context, id string) (int, error)
	SoftDeleteMenu(ctx context.Context, id string, updatedAt time.Time) error
}

// PostgresMenuStore 是基于 PostgreSQL 的菜单存储。
type PostgresMenuStore struct {
	pool *pgxpool.Pool
}

// NewPostgresMenuStore 创建 PostgreSQL 菜单存储。
func NewPostgresMenuStore(pool *pgxpool.Pool) (*PostgresMenuStore, error) {
	if pool == nil {
		return nil, errors.New("navigation: postgres pool is required")
	}
	return &PostgresMenuStore{pool: pool}, nil
}

func (s *PostgresMenuStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *PostgresMenuStore) CreateMenu(ctx context.Context, m Menu) error {
	var parentID any
	if m.ParentID != "" {
		parentID = m.ParentID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO navigation.menus (
			id, menu_id, parent_id, path, level, name, menu_type,
			route_path, component, icon, permission_code, sort_order, visible, status, created_at, updated_at, del_flag
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,0)
	`, m.ID, m.MenuID, parentID, m.Path, m.Level, m.Name, m.MenuType,
		m.RoutePath, m.Component, m.Icon, m.PermissionCode, m.SortOrder, m.Visible, m.Status, m.CreatedAt, m.UpdatedAt)
	return err
}

func (s *PostgresMenuStore) GetMenuByID(ctx context.Context, id string) (Menu, error) {
	var m Menu
	err := s.pool.QueryRow(ctx, `
		SELECT id, menu_id, COALESCE(parent_id, ''), path, level, name, menu_type,
		       route_path, component, icon, permission_code, sort_order, visible, status, created_at, updated_at
		FROM navigation.menus WHERE id = $1 AND del_flag = 0
	`, id).Scan(
		&m.ID, &m.MenuID, &m.ParentID, &m.Path, &m.Level, &m.Name, &m.MenuType,
		&m.RoutePath, &m.Component, &m.Icon, &m.PermissionCode, &m.SortOrder, &m.Visible, &m.Status, &m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Menu{}, ErrMenuNotFound
		}
		return Menu{}, err
	}
	return m, nil
}

func (s *PostgresMenuStore) ListMenus(ctx context.Context) ([]Menu, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, menu_id, COALESCE(parent_id, ''), path, level, name, menu_type,
		       route_path, component, icon, permission_code, sort_order, visible, status, created_at, updated_at
		FROM navigation.menus WHERE del_flag = 0
		ORDER BY level ASC, sort_order ASC, created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Menu
	for rows.Next() {
		var m Menu
		if err := rows.Scan(
			&m.ID, &m.MenuID, &m.ParentID, &m.Path, &m.Level, &m.Name, &m.MenuType,
			&m.RoutePath, &m.Component, &m.Icon, &m.PermissionCode, &m.SortOrder, &m.Visible, &m.Status, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresMenuStore) CountChildren(ctx context.Context, id string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(1) FROM navigation.menus WHERE parent_id = $1 AND del_flag = 0`, id).Scan(&n)
	return n, err
}

func (s *PostgresMenuStore) UpdateMenuSubtree(ctx context.Context, m Menu, oldPath string, levelDelta int) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var parentID any
	if m.ParentID != "" {
		parentID = m.ParentID
	}
	tag, err := tx.Exec(ctx, `
		UPDATE navigation.menus
		SET parent_id = $2, path = $3, level = $4, name = $5, menu_type = $6,
		    route_path = $7, component = $8, icon = $9, permission_code = $10,
		    sort_order = $11, visible = $12, status = $13, updated_at = $14
		WHERE id = $1 AND del_flag = 0
	`, m.ID, parentID, m.Path, m.Level, m.Name, m.MenuType,
		m.RoutePath, m.Component, m.Icon, m.PermissionCode,
		m.SortOrder, m.Visible, m.Status, m.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMenuNotFound
	}

	if oldPath != m.Path {
		if _, err := tx.Exec(ctx, `
			UPDATE navigation.menus
			SET path = $2 || substr(path, length($1) + 1),
			    level = level + $3,
			    updated_at = $4
			WHERE del_flag = 0 AND id <> $5 AND path LIKE $1 || '%'
		`, oldPath, m.Path, levelDelta, m.UpdatedAt, m.ID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *PostgresMenuStore) SoftDeleteMenu(ctx context.Context, id string, updatedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE navigation.menus SET del_flag = 1, updated_at = $2 WHERE id = $1 AND del_flag = 0`, id, updatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMenuNotFound
	}
	return nil
}

// Service 实现菜单编排与按用户权限过滤/空目录裁剪逻辑。
type Service struct {
	store    MenuStore
	resolver PermissionResolver
	nowFn    func() time.Time
}

// NewService 创建导航领域服务。
func NewService(store MenuStore, resolver PermissionResolver) (*Service, error) {
	if store == nil {
		return nil, errors.New("navigation: store is required")
	}
	return &Service{
		store:    store,
		resolver: resolver,
		nowFn:    func() time.Time { return time.Now().UTC() },
	}, nil
}

// Create 新增菜单节点。
func (s *Service) Create(ctx context.Context, in CreateMenuInput) (Menu, error) {
	name := strings.TrimSpace(in.Name)
	menuType := strings.TrimSpace(in.MenuType)
	if name == "" || !slices.Contains([]string{"directory", "menu", "button", "link"}, menuType) {
		return Menu{}, ErrInvalidMenu
	}
	id, err := newHexID()
	if err != nil {
		return Menu{}, err
	}
	parentID := strings.TrimSpace(in.ParentID)
	path := "/" + id + "/"
	level := 1
	if parentID != "" {
		parent, err := s.store.GetMenuByID(ctx, parentID)
		if err != nil {
			return Menu{}, err
		}
		path = parent.Path + id + "/"
		level = parent.Level + 1
	}
	visible := true
	if in.Visible != nil {
		visible = *in.Visible
	}
	now := s.nowFn()
	m := Menu{
		ID:             id,
		MenuID:         "mnu_" + id,
		ParentID:       parentID,
		Path:           path,
		Level:          level,
		Name:           name,
		MenuType:       menuType,
		RoutePath:      strings.TrimSpace(in.RoutePath),
		Component:      strings.TrimSpace(in.Component),
		Icon:           strings.TrimSpace(in.Icon),
		PermissionCode: strings.TrimSpace(in.PermissionCode),
		SortOrder:      in.SortOrder,
		Visible:        visible,
		Status:         "active",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := s.store.CreateMenu(ctx, m); err != nil {
		return Menu{}, err
	}
	return m, nil
}

// Delete 逻辑删除菜单节点（存在子菜单时拒绝删除）。
func (s *Service) Delete(ctx context.Context, id string) error {
	if _, err := s.store.GetMenuByID(ctx, strings.TrimSpace(id)); err != nil {
		return err
	}
	children, err := s.store.CountChildren(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if children > 0 {
		return ErrHasChildren
	}
	return s.store.SoftDeleteMenu(ctx, strings.TrimSpace(id), s.nowFn())
}

// Update 编辑菜单属性或调整父级目录（内置物化路径防成环校验，禁止指向自身或子孙节点）。
func (s *Service) Update(ctx context.Context, id string, in UpdateMenuInput) (Menu, error) {
	m, err := s.store.GetMenuByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return Menu{}, err
	}

	oldPath := m.Path
	levelDelta := 0

	if in.ParentID != nil {
		newParentID := strings.TrimSpace(*in.ParentID)
		if newParentID != m.ParentID {
			if newParentID == m.ID {
				return Menu{}, ErrCycleDetected
			}
			if newParentID == "" {
				m.ParentID = ""
				m.Path = "/" + m.ID + "/"
				levelDelta = 1 - m.Level
				m.Level = 1
			} else {
				parent, err := s.store.GetMenuByID(ctx, newParentID)
				if err != nil {
					if errors.Is(err, ErrMenuNotFound) {
						return Menu{}, ErrParentNotFound
					}
					return Menu{}, err
				}
				if strings.HasPrefix(parent.Path, oldPath) {
					return Menu{}, ErrCycleDetected
				}
				m.ParentID = parent.ID
				m.Path = parent.Path + m.ID + "/"
				newLevel := parent.Level + 1
				levelDelta = newLevel - m.Level
				m.Level = newLevel
			}
		}
	}

	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			return Menu{}, ErrInvalidMenu
		}
		m.Name = trimmed
	}
	if in.MenuType != nil {
		mt := strings.TrimSpace(*in.MenuType)
		if !slices.Contains([]string{"directory", "menu", "button", "link"}, mt) {
			return Menu{}, ErrInvalidMenu
		}
		m.MenuType = mt
	}
	if in.RoutePath != nil {
		m.RoutePath = strings.TrimSpace(*in.RoutePath)
	}
	if in.Component != nil {
		m.Component = strings.TrimSpace(*in.Component)
	}
	if in.Icon != nil {
		m.Icon = strings.TrimSpace(*in.Icon)
	}
	if in.PermissionCode != nil {
		m.PermissionCode = strings.TrimSpace(*in.PermissionCode)
	}
	if in.SortOrder != nil {
		m.SortOrder = *in.SortOrder
	}
	if in.Visible != nil {
		m.Visible = *in.Visible
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "disabled" {
			return Menu{}, ErrInvalidMenu
		}
		m.Status = *in.Status
	}
	m.UpdatedAt = s.nowFn()

	if err := s.store.UpdateMenuSubtree(ctx, m, oldPath, levelDelta); err != nil {
		return Menu{}, err
	}
	return m, nil
}

// ListAllTree 返回管理端完整菜单树。
func (s *Service) ListAllTree(ctx context.Context) ([]*MenuNode, error) {
	menus, err := s.store.ListMenus(ctx)
	if err != nil {
		return nil, err
	}
	return buildMenuTree(menus), nil
}

// ListMyMenus 按当前登录用户的权限集合过滤菜单并自动裁剪没有任何可见子节点的空目录。
func (s *Service) ListMyMenus(ctx context.Context, userID string) ([]*MenuNode, error) {
	var perms []string
	var isSuperAdmin bool
	if s.resolver != nil {
		var err error
		perms, isSuperAdmin, err = s.resolver.ResolveUserPermissions(ctx, userID)
		if err != nil {
			return nil, err
		}
	}
	permSet := make(map[string]struct{}, len(perms))
	for _, p := range perms {
		permSet[p] = struct{}{}
	}

	menus, err := s.store.ListMenus(ctx)
	if err != nil {
		return nil, err
	}

	// 仅保留启用、可见且非 button 的导航项
	filtered := make([]Menu, 0, len(menus))
	for _, m := range menus {
		if m.Status != "active" || !m.Visible || m.MenuType == "button" {
			continue
		}
		if !isSuperAdmin && m.PermissionCode != "" {
			if _, ok := permSet[m.PermissionCode]; !ok {
				continue
			}
		}
		filtered = append(filtered, m)
	}

	tree := buildMenuTree(filtered)
	return pruneEmptyDirectories(tree), nil
}

func buildMenuTree(menus []Menu) []*MenuNode {
	nodes := make(map[string]*MenuNode, len(menus))
	for _, m := range menus {
		nodes[m.ID] = &MenuNode{Menu: m}
	}
	var roots []*MenuNode
	for _, m := range menus {
		node := nodes[m.ID]
		if m.ParentID == "" {
			roots = append(roots, node)
			continue
		}
		if parent, ok := nodes[m.ParentID]; ok {
			parent.Children = append(parent.Children, node)
		}
	}
	return roots
}

func pruneEmptyDirectories(nodes []*MenuNode) []*MenuNode {
	out := make([]*MenuNode, 0, len(nodes))
	for _, n := range nodes {
		if len(n.Children) > 0 {
			n.Children = pruneEmptyDirectories(n.Children)
		}
		if n.MenuType == "directory" && len(n.Children) == 0 {
			continue
		}
		out = append(out, n)
	}
	return out
}

// Options 定义 navigation 模块装配参数。
type Options struct {
	PermissionResolver PermissionResolver
}

// Module 是受 tenon.App 托管的导航菜单模块。
type Module struct {
	svc   *Service
	store MenuStore
}

// New 使用 PostgreSQL 连接池显式装配 navigation 模块。
func New(pool *pgxpool.Pool, opts Options) (*Module, error) {
	store, err := NewPostgresMenuStore(pool)
	if err != nil {
		return nil, err
	}
	return NewWithStore(store, opts)
}

// NewWithStore 通过自定义存储接口装配模块（便于离线单元测试）。
func NewWithStore(store MenuStore, opts Options) (*Module, error) {
	svc, err := NewService(store, opts.PermissionResolver)
	if err != nil {
		return nil, err
	}
	return &Module{svc: svc, store: store}, nil
}

func (m *Module) Name() string                       { return "navigation" }
func (m *Module) Init(context.Context) error         { return nil }
func (m *Module) Start(context.Context) error        { return nil }
func (m *Module) Stop(context.Context) error         { return nil }
func (m *Module) HealthCheck(ctx context.Context) error { return m.store.Ping(ctx) }
func (m *Module) Service() *Service                  { return m.svc }

// RegisterRoutes 挂载用户动态菜单接口 GET /api/v1/navigation/menus/me。
func (m *Module) RegisterRoutes(router httpserver.Router, authMW httpserver.Middleware, userIDFromCtx UserIDExtractor) {
	nav := router.Group("/api/v1/navigation", authMW)
	nav.HandleFunc("GET /menus/me", func(w http.ResponseWriter, r *http.Request) {
		userID, ok := userIDFromCtx(r.Context())
		if !ok || userID == "" {
			httpserver.WriteError(w, errx.Unauthorized("UNAUTHORIZED", "未认证请求"))
			return
		}
		menus, err := m.svc.ListMyMenus(r.Context(), userID)
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": menus})
	})
}

// RegisterAdminRoutes 挂载菜单管理端路由。
func (m *Module) RegisterAdminRoutes(router httpserver.Router, authMW httpserver.Middleware, requirePerm PermissionGuard) {
	admin := router.Group("/api/v1/admin/navigation", authMW)
	wrap := func(perm string) httpserver.Router {
		if requirePerm != nil {
			return admin.Group("", requirePerm(perm))
		}
		return admin
	}
	wrap("tenon:menu:read").HandleFunc("GET /menus", func(w http.ResponseWriter, r *http.Request) {
		tree, err := m.svc.ListAllTree(r.Context())
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"items": tree})
	})
	wrap("tenon:menu:create").HandleFunc("POST /menus", func(w http.ResponseWriter, r *http.Request) {
		var in CreateMenuInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			httpserver.WriteError(w, errx.BadRequest("NAV_BAD_REQUEST", "请求体格式错误"))
			return
		}
		menu, err := m.svc.Create(r.Context(), in)
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusCreated, menu)
	})
	wrap("tenon:menu:update").HandleFunc("PUT /menus/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in UpdateMenuInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			httpserver.WriteError(w, errx.BadRequest("NAV_BAD_REQUEST", "请求体格式错误"))
			return
		}
		menu, err := m.svc.Update(r.Context(), r.PathValue("id"), in)
		if err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, menu)
	})
	wrap("tenon:menu:delete").HandleFunc("DELETE /menus/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := m.svc.Delete(r.Context(), r.PathValue("id")); err != nil {
			httpserver.WriteError(w, err)
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
}

func newHexID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
