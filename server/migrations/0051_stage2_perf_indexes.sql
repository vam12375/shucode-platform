-- 第二阶段性能索引治理：将高频轮询/活跃队列改造为部分索引、补齐缺失索引与覆盖索引、优化高频更新表 fillfactor。

-- 1. gateway_background_generations：改造为部分索引，避免轮询扫描海量已完成历史行。
DROP INDEX IF EXISTS gateway_background_generations_due_idx;
CREATE INDEX gateway_background_generations_due_idx
  ON gateway_background_generations (next_poll_at, created_at)
  WHERE completed_at IS NULL
    AND COALESCE(last_error, '') NOT IN ('background_endpoint_unverified', 'background_settled_result_unavailable');

-- 2. quota_reservations：拆分非部分索引为精确部分索引，覆盖活跃列表、过期回收与遗留预算查询。
DROP INDEX IF EXISTS quota_reservations_open_idx;
CREATE INDEX quota_reservations_open_created_idx
  ON quota_reservations (created_at ASC)
  WHERE status = 'reserved';
CREATE INDEX quota_reservations_expirable_idx
  ON quota_reservations (expires_at)
  WHERE status = 'reserved'
    AND held_by_task = false
    AND retain_until_settled = false
    AND postpaid = false;
CREATE INDEX quota_reservations_open_team_idx
  ON quota_reservations (team_id)
  WHERE status = 'reserved';

-- 3. pending_settlements：部分索引同时覆盖 pending 与 failed，支撑补偿轮询与运维概览计数。
DROP INDEX IF EXISTS pending_settlements_due_idx;
CREATE INDEX pending_settlements_active_idx
  ON pending_settlements (status, next_attempt_at ASC, created_at ASC)
  WHERE status IN ('pending', 'failed');

-- 4. sessions / device_tokens / login_flows：补齐按用户、创建时间分页与过期清理索引。
CREATE INDEX IF NOT EXISTS sessions_user_id_idx
  ON sessions (user_id);
CREATE INDEX IF NOT EXISTS sessions_expires_at_idx
  ON sessions (expires_at);

CREATE INDEX IF NOT EXISTS device_tokens_created_idx
  ON device_tokens (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS device_tokens_user_created_idx
  ON device_tokens (user_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS device_tokens_active_last_used_idx
  ON device_tokens (last_used_at)
  WHERE revoked_at IS NULL;

CREATE INDEX IF NOT EXISTS login_flows_expires_at_idx
  ON login_flows (expires_at);
CREATE INDEX IF NOT EXISTS login_flows_active_user_idx
  ON login_flows (user_id)
  WHERE status IN ('pending', 'authorized');

-- 5. payment_orders / team_asset_deletion_requests / team_quota_requests / admin_alert_events：补齐排序与待审部分索引。
CREATE INDEX IF NOT EXISTS payment_orders_created_idx
  ON payment_orders (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS team_asset_deletions_pending_list_idx
  ON team_asset_deletion_requests (team_id, created_at DESC, id DESC)
  WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS team_quota_requests_created_idx
  ON team_quota_requests (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS admin_alert_events_created_idx
  ON admin_alert_events (created_at DESC);

-- 6. usage_records：升级为带 INCLUDE 的覆盖索引（替换前缀冗余索引），缩短准入预算与流水查询回表开销。
DROP INDEX IF EXISTS usage_records_team_idx;
DROP INDEX IF EXISTS usage_records_api_key_created_idx;
CREATE INDEX usage_records_team_created_id_idx
  ON usage_records (team_id, created_at DESC, id DESC)
  INCLUDE (credits_micro, user_id);
CREATE INDEX usage_records_team_user_created_idx
  ON usage_records (team_id, user_id, created_at DESC)
  INCLUDE (credits_micro);
CREATE INDEX usage_records_api_key_credits_idx
  ON usage_records (api_key_id, created_at DESC, id DESC)
  INCLUDE (credits_micro, user_id)
  WHERE api_key_id IS NOT NULL;

-- 7. 高频更新表留出页内空间，提高 PostgreSQL HOT Update 命中率。
ALTER TABLE teams SET (fillfactor = 80);
ALTER TABLE device_tokens SET (fillfactor = 80);
ALTER TABLE personal_api_keys SET (fillfactor = 80);
ALTER TABLE sessions SET (fillfactor = 80);
ALTER TABLE usage_hourly_rollups SET (fillfactor = 80);
