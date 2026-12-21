CREATE SCHEMA IF NOT EXISTS authz;

CREATE TABLE IF NOT EXISTS authz.roles (
    id VARCHAR(32) PRIMARY KEY,
    role_id VARCHAR(40) NOT NULL UNIQUE,
    code VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    is_system BOOLEAN NOT NULL DEFAULT FALSE,
    status VARCHAR(16) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE authz.roles IS 'RBAC 角色表';
COMMENT ON COLUMN authz.roles.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN authz.roles.role_id IS '对外角色业务标识（格式 rol_<32位hex>）';
COMMENT ON COLUMN authz.roles.code IS '角色编码（全表唯一含逻辑删除记录，内置 super_admin）';
COMMENT ON COLUMN authz.roles.name IS '角色名称';
COMMENT ON COLUMN authz.roles.description IS '角色描述';
COMMENT ON COLUMN authz.roles.is_system IS '是否为系统内置角色（内置角色禁止删除或修改核心编码）';
COMMENT ON COLUMN authz.roles.status IS '角色状态（active 启用 / disabled 停用）';
COMMENT ON COLUMN authz.roles.created_at IS '创建时间';
COMMENT ON COLUMN authz.roles.updated_at IS '更新时间';
COMMENT ON COLUMN authz.roles.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE TABLE IF NOT EXISTS authz.permissions (
    id VARCHAR(32) PRIMARY KEY,
    code VARCHAR(128) NOT NULL UNIQUE,
    module VARCHAR(64) NOT NULL,
    perm_type VARCHAR(16) NOT NULL CHECK (perm_type IN ('api', 'menu', 'button')),
    name VARCHAR(128) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);

COMMENT ON TABLE authz.permissions IS '权限点目录表（由 PermissionRegistry 启动幂等同步）';
COMMENT ON COLUMN authz.permissions.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN authz.permissions.code IS '权限编码（如 tenon:role:read）';
COMMENT ON COLUMN authz.permissions.module IS '所属模块标识';
COMMENT ON COLUMN authz.permissions.perm_type IS '权限类型（api 接口 / menu 菜单 / button 按钮）';
COMMENT ON COLUMN authz.permissions.name IS '权限名称';
COMMENT ON COLUMN authz.permissions.description IS '权限描述';
COMMENT ON COLUMN authz.permissions.created_at IS '创建时间';
COMMENT ON COLUMN authz.permissions.updated_at IS '更新时间';

CREATE TABLE IF NOT EXISTS authz.role_permissions (
    role_id VARCHAR(40) NOT NULL REFERENCES authz.roles (role_id) ON DELETE CASCADE,
    permission_code VARCHAR(128) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (role_id, permission_code)
);

COMMENT ON TABLE authz.role_permissions IS '角色与权限点关联表';
COMMENT ON COLUMN authz.role_permissions.role_id IS '角色业务标识（对应 authz.roles.role_id）';
COMMENT ON COLUMN authz.role_permissions.permission_code IS '权限编码（对应 authz.permissions.code）';
COMMENT ON COLUMN authz.role_permissions.created_at IS '创建时间';

CREATE TABLE IF NOT EXISTS authz.user_roles (
    id VARCHAR(32) PRIMARY KEY,
    user_id VARCHAR(40) NOT NULL,
    role_id VARCHAR(40) NOT NULL REFERENCES authz.roles (role_id),
    scope_type VARCHAR(16) NOT NULL DEFAULT 'global',
    scope_org_id VARCHAR(40) NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE authz.user_roles IS '用户与角色绑定关系表';
COMMENT ON COLUMN authz.user_roles.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN authz.user_roles.user_id IS '用户业务标识（对应 identity.users.user_id）';
COMMENT ON COLUMN authz.user_roles.role_id IS '角色业务标识（对应 authz.roles.role_id）';
COMMENT ON COLUMN authz.user_roles.scope_type IS '授权作用域类型（当前默认 global）';
COMMENT ON COLUMN authz.user_roles.scope_org_id IS '预留组织范围 ID（当前版本恒为 NULL）';
COMMENT ON COLUMN authz.user_roles.created_at IS '创建时间';
COMMENT ON COLUMN authz.user_roles.updated_at IS '更新时间';
COMMENT ON COLUMN authz.user_roles.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE UNIQUE INDEX IF NOT EXISTS uq_authz_user_roles_active ON authz.user_roles (user_id, role_id, scope_type) WHERE del_flag = 0;
CREATE INDEX IF NOT EXISTS idx_authz_user_roles_user ON authz.user_roles (user_id, del_flag);
CREATE INDEX IF NOT EXISTS idx_authz_role_permissions_role ON authz.role_permissions (role_id);
