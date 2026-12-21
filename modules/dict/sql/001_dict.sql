CREATE SCHEMA IF NOT EXISTS dict;

CREATE TABLE IF NOT EXISTS dict.dict_types (
    id VARCHAR(32) PRIMARY KEY,
    code VARCHAR(64) NOT NULL UNIQUE,
    name VARCHAR(128) NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    remark TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE dict.dict_types IS '系统字典类型主表';
COMMENT ON COLUMN dict.dict_types.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN dict.dict_types.code IS '字典类型唯一编码（如 user_status、gender）';
COMMENT ON COLUMN dict.dict_types.name IS '字典类型名称';
COMMENT ON COLUMN dict.dict_types.status IS '状态（active 启用 / disabled 停用）';
COMMENT ON COLUMN dict.dict_types.remark IS '备注说明';
COMMENT ON COLUMN dict.dict_types.created_at IS '创建时间';
COMMENT ON COLUMN dict.dict_types.updated_at IS '更新时间';
COMMENT ON COLUMN dict.dict_types.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE INDEX IF NOT EXISTS idx_dict_types_status ON dict.dict_types (status, del_flag);

CREATE TABLE IF NOT EXISTS dict.dict_items (
    id VARCHAR(32) PRIMARY KEY,
    type_code VARCHAR(64) NOT NULL REFERENCES dict.dict_types (code) ON DELETE RESTRICT,
    label VARCHAR(128) NOT NULL,
    value VARCHAR(128) NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    status VARCHAR(16) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    extra JSONB NOT NULL DEFAULT '{}'::jsonb,
    remark TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE dict.dict_items IS '系统字典项明细表';
COMMENT ON COLUMN dict.dict_items.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN dict.dict_items.type_code IS '所属字典类型编码（对应 dict.dict_types.code）';
COMMENT ON COLUMN dict.dict_items.label IS '字典项显示标签';
COMMENT ON COLUMN dict.dict_items.value IS '字典项业务值';
COMMENT ON COLUMN dict.dict_items.sort_order IS '同类型下排序号（升序）';
COMMENT ON COLUMN dict.dict_items.is_default IS '是否为默认选中项';
COMMENT ON COLUMN dict.dict_items.status IS '状态（active 启用 / disabled 停用）';
COMMENT ON COLUMN dict.dict_items.extra IS '扩展元数据（JSONB，如前端徽标颜色、图标等）';
COMMENT ON COLUMN dict.dict_items.remark IS '备注说明';
COMMENT ON COLUMN dict.dict_items.created_at IS '创建时间';
COMMENT ON COLUMN dict.dict_items.updated_at IS '更新时间';
COMMENT ON COLUMN dict.dict_items.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE UNIQUE INDEX IF NOT EXISTS uq_dict_items_type_value ON dict.dict_items (type_code, value) WHERE del_flag = 0;
CREATE INDEX IF NOT EXISTS idx_dict_items_type_sort ON dict.dict_items (type_code, del_flag, status, sort_order);
