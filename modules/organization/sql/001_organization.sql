CREATE SCHEMA IF NOT EXISTS organization;

CREATE TABLE IF NOT EXISTS organization.organizations (
    id VARCHAR(32) PRIMARY KEY,
    org_id VARCHAR(40) NOT NULL UNIQUE,
    parent_id VARCHAR(32) NULL REFERENCES organization.organizations (id),
    path TEXT NOT NULL,
    level INTEGER NOT NULL CHECK (level >= 1),
    code VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    org_type VARCHAR(32) NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    status VARCHAR(16) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE organization.organizations IS '统一组织架构树表（采用物化路径防环）';
COMMENT ON COLUMN organization.organizations.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN organization.organizations.org_id IS '对外组织业务标识（格式 org_<32位hex>）';
COMMENT ON COLUMN organization.organizations.parent_id IS '父级组织主键 ID（根节点为 NULL）';
COMMENT ON COLUMN organization.organizations.path IS '物化路径（如 /<root_id>/<self_id>/）';
COMMENT ON COLUMN organization.organizations.level IS '组织层级深度（根节点为 1）';
COMMENT ON COLUMN organization.organizations.code IS '组织编码（全表唯一含逻辑删除记录）';
COMMENT ON COLUMN organization.organizations.name IS '组织名称';
COMMENT ON COLUMN organization.organizations.org_type IS '组织类型（如 company/department/team）';
COMMENT ON COLUMN organization.organizations.sort_order IS '同级排序号';
COMMENT ON COLUMN organization.organizations.status IS '组织状态（active 启用 / disabled 停用）';
COMMENT ON COLUMN organization.organizations.created_at IS '创建时间';
COMMENT ON COLUMN organization.organizations.updated_at IS '更新时间';
COMMENT ON COLUMN organization.organizations.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE INDEX IF NOT EXISTS idx_organization_orgs_path ON organization.organizations (path text_pattern_ops);
CREATE INDEX IF NOT EXISTS idx_organization_orgs_parent ON organization.organizations (parent_id, del_flag, sort_order);
CREATE INDEX IF NOT EXISTS idx_organization_orgs_status ON organization.organizations (status, del_flag);

CREATE TABLE IF NOT EXISTS organization.user_organizations (
    id VARCHAR(32) PRIMARY KEY,
    user_id VARCHAR(40) NOT NULL,
    org_id VARCHAR(40) NOT NULL,
    is_primary BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE organization.user_organizations IS '用户多组织归属关系表';
COMMENT ON COLUMN organization.user_organizations.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN organization.user_organizations.user_id IS '用户业务标识（对应 identity.users.user_id）';
COMMENT ON COLUMN organization.user_organizations.org_id IS '组织业务标识（对应 organization.organizations.org_id）';
COMMENT ON COLUMN organization.user_organizations.is_primary IS '是否为主组织（同一有效用户最多一个主组织）';
COMMENT ON COLUMN organization.user_organizations.created_at IS '创建时间';
COMMENT ON COLUMN organization.user_organizations.updated_at IS '更新时间';
COMMENT ON COLUMN organization.user_organizations.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE UNIQUE INDEX IF NOT EXISTS uq_user_organizations_active ON organization.user_organizations (user_id, org_id) WHERE del_flag = 0;
CREATE UNIQUE INDEX IF NOT EXISTS uq_user_organizations_primary ON organization.user_organizations (user_id) WHERE del_flag = 0 AND is_primary = TRUE;
CREATE INDEX IF NOT EXISTS idx_user_organizations_org ON organization.user_organizations (org_id, del_flag);
