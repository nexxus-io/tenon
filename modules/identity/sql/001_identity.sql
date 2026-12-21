CREATE SCHEMA IF NOT EXISTS identity;

CREATE TABLE IF NOT EXISTS identity.users (
    id VARCHAR(32) PRIMARY KEY,
    user_id VARCHAR(40) NOT NULL UNIQUE,
    username VARCHAR(64) NOT NULL UNIQUE,
    phone VARCHAR(32) NULL UNIQUE CHECK (phone IS NULL OR phone <> ''),
    email VARCHAR(255) NULL UNIQUE CHECK (email IS NULL OR (email <> '' AND email = lower(email))),
    display_name VARCHAR(100) NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    must_change_password BOOLEAN NOT NULL DEFAULT FALSE,
    last_login_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    del_flag SMALLINT NOT NULL DEFAULT 0 CHECK (del_flag IN (0, 1))
);

COMMENT ON TABLE identity.users IS '系统用户权威主表';
COMMENT ON COLUMN identity.users.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN identity.users.user_id IS '对外用户业务标识（格式 usr_<32位hex>）';
COMMENT ON COLUMN identity.users.username IS '登录用户名（全表唯一含逻辑删除记录）';
COMMENT ON COLUMN identity.users.phone IS '手机号（可空，未填必须为 NULL，全表唯一含逻辑删除记录）';
COMMENT ON COLUMN identity.users.email IS '邮箱（可空且统一小写，未填必须为 NULL，全表唯一含逻辑删除记录）';
COMMENT ON COLUMN identity.users.display_name IS '用户显示名称';
COMMENT ON COLUMN identity.users.password_hash IS 'Argon2id 口令哈希';
COMMENT ON COLUMN identity.users.status IS '账号状态（active 启用 / disabled 禁用）';
COMMENT ON COLUMN identity.users.must_change_password IS '是否强制首次登录修改密码';
COMMENT ON COLUMN identity.users.last_login_at IS '最近登录时间';
COMMENT ON COLUMN identity.users.created_at IS '创建时间';
COMMENT ON COLUMN identity.users.updated_at IS '更新时间';
COMMENT ON COLUMN identity.users.del_flag IS '逻辑删除标记（0 正常 / 1 已删除）';

CREATE INDEX IF NOT EXISTS idx_identity_users_status_delflag ON identity.users (status, del_flag);

CREATE TABLE IF NOT EXISTS identity.login_logs (
    id VARCHAR(32) PRIMARY KEY,
    user_id VARCHAR(40) NULL,
    login_account VARCHAR(255) NOT NULL,
    session_id VARCHAR(32) NULL,
    client_ip VARCHAR(64) NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    outcome VARCHAR(16) NOT NULL CHECK (outcome IN ('success', 'failed', 'locked')),
    failure_reason VARCHAR(128) NOT NULL DEFAULT '',
    occurred_at TIMESTAMPTZ NOT NULL
);

COMMENT ON TABLE identity.login_logs IS '用户登录日志表';
COMMENT ON COLUMN identity.login_logs.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN identity.login_logs.user_id IS '关联用户业务标识（未知账号时为 NULL）';
COMMENT ON COLUMN identity.login_logs.login_account IS '登录时输入的账号（用户名/邮箱/手机号）';
COMMENT ON COLUMN identity.login_logs.session_id IS '登录成功颁发的会话 ID（32位hex，失败时为 NULL）';
COMMENT ON COLUMN identity.login_logs.client_ip IS '客户端 IP 地址';
COMMENT ON COLUMN identity.login_logs.user_agent IS '客户端 User-Agent';
COMMENT ON COLUMN identity.login_logs.outcome IS '登录结果（success 成功 / failed 失败 / locked 锁定）';
COMMENT ON COLUMN identity.login_logs.failure_reason IS '失败原因摘要';
COMMENT ON COLUMN identity.login_logs.occurred_at IS '登录发生时间';

CREATE INDEX IF NOT EXISTS idx_identity_login_logs_user_time ON identity.login_logs (user_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_identity_login_logs_time ON identity.login_logs (occurred_at DESC);
