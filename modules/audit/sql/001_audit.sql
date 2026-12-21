CREATE SCHEMA IF NOT EXISTS audit;

CREATE TABLE IF NOT EXISTS audit.events (
    id VARCHAR(32) PRIMARY KEY,
    actor_id VARCHAR(128) NOT NULL DEFAULT '',
    actor_kind VARCHAR(32) NOT NULL DEFAULT '',
    outcome VARCHAR(16) NOT NULL CHECK (outcome IN ('success', 'denied', 'failure')),
    action VARCHAR(128) NOT NULL CHECK (char_length(action) BETWEEN 1 AND 128),
    target_kind VARCHAR(64) NOT NULL CHECK (char_length(target_kind) BETWEEN 1 AND 64),
    target_id VARCHAR(200) NOT NULL CHECK (octet_length(target_id) BETWEEN 1 AND 200),
    request_id VARCHAR(128) NOT NULL DEFAULT '',
    reason_code VARCHAR(64) NOT NULL DEFAULT '',
    prev_hash VARCHAR(128) NOT NULL DEFAULT '',
    record_hash VARCHAR(128) NOT NULL DEFAULT '',
    occurred_at TIMESTAMPTZ NOT NULL
);

COMMENT ON TABLE audit.events IS '系统安全审计事件表（记录成功、越权拒绝与失败操作）';
COMMENT ON COLUMN audit.events.id IS '主键（32位无连字符十六进制 UUID）';
COMMENT ON COLUMN audit.events.actor_id IS '操作主体业务标识（如 usr_<32位hex> 或系统标识）';
COMMENT ON COLUMN audit.events.actor_kind IS '操作主体类型（如 user、system）';
COMMENT ON COLUMN audit.events.outcome IS '操作结果状态（success 成功 / denied 越权拒绝 / failure 失败）';
COMMENT ON COLUMN audit.events.action IS '动作编码（如 auth.login、org.create、dict.update）';
COMMENT ON COLUMN audit.events.target_kind IS '目标资源类型';
COMMENT ON COLUMN audit.events.target_id IS '目标资源业务标识';
COMMENT ON COLUMN audit.events.request_id IS '请求链路追踪标识（X-Request-Id）';
COMMENT ON COLUMN audit.events.reason_code IS '拒绝或失败原因编码';
COMMENT ON COLUMN audit.events.prev_hash IS '防篡改链前序摘要预留字段';
COMMENT ON COLUMN audit.events.record_hash IS '防篡改记录摘要预留字段';
COMMENT ON COLUMN audit.events.occurred_at IS '事件发生时间';

CREATE INDEX IF NOT EXISTS idx_audit_events_occurred ON audit.events (occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_events_actor ON audit.events (actor_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_events_outcome ON audit.events (outcome, occurred_at DESC);
