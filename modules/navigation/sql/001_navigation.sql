CREATE SCHEMA IF NOT EXISTS navigation;

CREATE TABLE IF NOT EXISTS navigation.menus (
    id VARCHAR(32) PRIMARY KEY,
    menu_id VARCHAR(40) NOT NULL UNIQUE,
    parent_id VARCHAR(32) NULL REFERENCES navigation.menus (id),
    path TEXT NOT NULL,
    level INTEGER NOT NULL CHECK (level >= 1),
    name VARCHAR(128) NOT NULL,
    menu_type VARCHAR(16) NOT NULL CHECK (menu_type IN ('directory', 'menu', 'button', 'link')),
    route_path VARCHAR(255) NOT NULL DEFAULT '',
    component VARCHAR(255) NOT NULL DEFAULT '',
    icon VARCHAR(64) NOT NULL DEFAULT '',
    permission_code VARCHAR(128) NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    visible BOOLEAN NOT NULL DEFAULT TRUE,
    status VARCHAR(16) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE navigation.menus IS '工作台菜单与按钮编排表（采用物化路径防环）';
COMMENT ON COLUMN navigation.menus.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN navigation.menus.menu_id IS '对外菜单业务标识（格式 mnu_<32位hex>）';
COMMENT ON COLUMN navigation.menus.parent_id IS '父级菜单主键 ID（根节点为 NULL）';
COMMENT ON COLUMN navigation.menus.path IS '物化路径（如 /<root_id>/<self_id>/）';
COMMENT ON COLUMN navigation.menus.level IS '菜单层级深度（根节点为 1）';
COMMENT ON COLUMN navigation.menus.name IS '菜单/按钮名称';
COMMENT ON COLUMN navigation.menus.menu_type IS '节点类型（directory 目录 / menu 菜单 / button 按钮 / link 外链）';
COMMENT ON COLUMN navigation.menus.route_path IS '前端路由路径或外链地址';
COMMENT ON COLUMN navigation.menus.component IS '前端组件标识';
COMMENT ON COLUMN navigation.menus.icon IS '图标标识';
COMMENT ON COLUMN navigation.menus.permission_code IS '关联权限编码（空表示登录即可见）';
COMMENT ON COLUMN navigation.menus.sort_order IS '同级排序号';
COMMENT ON COLUMN navigation.menus.visible IS '是否在侧边栏/导航中可见';
COMMENT ON COLUMN navigation.menus.status IS '菜单状态（active 启用 / disabled 停用）';
COMMENT ON COLUMN navigation.menus.created_at IS '创建时间';
COMMENT ON COLUMN navigation.menus.updated_at IS '更新时间';
COMMENT ON COLUMN navigation.menus.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE INDEX IF NOT EXISTS idx_navigation_menus_path ON navigation.menus (path text_pattern_ops);
CREATE INDEX IF NOT EXISTS idx_navigation_menus_parent ON navigation.menus (parent_id, del_flag, sort_order);
CREATE INDEX IF NOT EXISTS idx_navigation_menus_status ON navigation.menus (status, del_flag);
