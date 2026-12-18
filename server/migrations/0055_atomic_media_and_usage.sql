-- 处理曾在开发库执行过早期异步 0052 的情况。只有该版本将原表换成了视图。
-- 按明细校准异步停机缺口，保留没有明细的历史桶。首次从 0051 升级无需扫描历史用量。
DO $$
BEGIN
  IF (SELECT relkind FROM pg_class WHERE oid='usage_hourly_rollups'::regclass)='v' THEN
    LOCK TABLE usage_records, usage_hourly_rollup_shards IN SHARE ROW EXCLUSIVE MODE;
    DROP VIEW usage_hourly_rollups;
    CREATE TABLE usage_hourly_rollups (LIKE usage_hourly_rollup_shards INCLUDING DEFAULTS) WITH (fillfactor=80);
    ALTER TABLE usage_hourly_rollups DROP COLUMN shard_id, ADD PRIMARY KEY (bucket_start);
    ALTER TABLE usage_hourly_rollup_shards INHERIT usage_hourly_rollups;
    INSERT INTO usage_hourly_rollups
      (bucket_start, requests, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, credits_micro, latency_ms_sum)
    SELECT date_trunc('hour', created_at, 'UTC'), count(*), sum(input_tokens), sum(output_tokens),
           sum(cache_read_tokens), sum(cache_creation_tokens), sum(credits_micro), coalesce(sum(latency_ms),0)
    FROM usage_records GROUP BY 1;
    -- 仅替换存在明细的小时，保留只有历史汇总的时段。
    DELETE FROM usage_hourly_rollup_shards s USING ONLY usage_hourly_rollups h
    WHERE s.bucket_start=h.bucket_start;
  END IF;
END;
$$;

-- 部分升级过的库可能已被旧实例继续写入，不能在配额分叉时直接上线。
LOCK TABLE teams, team_asset_quotas, team_assets IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
  IF EXISTS (
    SELECT FROM teams t LEFT JOIN team_asset_quotas q ON q.team_id=t.id
    LEFT JOIN (SELECT team_id, sum(size) AS bytes FROM team_assets GROUP BY team_id) a ON a.team_id=t.id
    WHERE q.team_id IS NULL OR q.used_bytes <> coalesce(a.bytes,0) OR q.revision < t.team_asset_revision
  ) THEN
    RAISE EXCEPTION '团队素材用量或版本不一致，请先核对资产明细';
  END IF;
END;
$$;

-- 旧进程写回 JSON 或旧配额列会让两套数据悄悄分叉。切换后拒绝这些过期写入。
ALTER TABLE platform_config ADD CONSTRAINT media_keys_migrated
  CHECK (key <> 'media:projects:v1' AND key NOT LIKE 'media:project:%' AND key NOT LIKE 'media:assets:%');

CREATE FUNCTION reject_legacy_asset_quota_write() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '团队素材配额已迁移，请使用新版 API';
END;
$$;
CREATE TRIGGER reject_legacy_asset_quota_write
BEFORE UPDATE OF team_asset_used_bytes, team_asset_revision ON teams
FOR EACH ROW EXECUTE FUNCTION reject_legacy_asset_quota_write();

-- 对不存在的资产 FOR UPDATE 锁不到任何行。每个团队维护一条计数，随插入或物理删除
-- 同事务增减；ON CONFLICT DO NOTHING 和软删除均不触发增减。
LOCK TABLE media_assets IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE media_asset_counts (
  team_id text PRIMARY KEY,
  asset_count bigint NOT NULL CHECK (asset_count >= 0)
) WITH (fillfactor=80);
INSERT INTO media_asset_counts SELECT team_id, count(*) FROM media_assets GROUP BY team_id;

CREATE FUNCTION count_media_asset_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP='INSERT' THEN
    INSERT INTO media_asset_counts(team_id, asset_count) VALUES (NEW.team_id, 1)
    ON CONFLICT(team_id) DO UPDATE SET asset_count=media_asset_counts.asset_count+1;
  ELSE
    UPDATE media_asset_counts SET asset_count=asset_count-1 WHERE team_id=OLD.team_id;
    IF NOT FOUND THEN
      RAISE EXCEPTION '媒体资产计数缺失';
    END IF;
  END IF;
  RETURN NULL;
END;
$$;
CREATE TRIGGER media_asset_count_change AFTER INSERT OR DELETE ON media_assets
FOR EACH ROW EXECUTE FUNCTION count_media_asset_change();
