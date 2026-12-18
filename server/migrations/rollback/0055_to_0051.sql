-- 手工降级专用。停所有写入端并保存当前库的备份后，以 psql -v ON_ERROR_STOP=1 执行。
-- 只回退结构，不用旧快照覆盖切换后新产生的账务、媒体项目、墓碑或调度记录。
BEGIN;
SET LOCAL lock_timeout='10s';
LOCK TABLE platform_migrations IN EXCLUSIVE MODE;
DO $$
BEGIN
  IF (SELECT count(*) FROM platform_migrations WHERE name >= '0052') <> 4 OR
     (SELECT count(*) FROM platform_migrations WHERE name IN (
        '0052_usage_hourly_rollup_shards.sql','0053_team_asset_quotas.sql',
        '0054_media_relational_tables.sql','0055_atomic_media_and_usage.sql')) <> 4 THEN
    RAISE EXCEPTION '只允许从完整的 0055 版本降级';
  END IF;
END;
$$;

LOCK TABLE teams, team_asset_quotas, platform_config, team_asset_deletion_requests,
    media_projects, media_assets, media_project_checks, usage_hourly_rollups IN ACCESS EXCLUSIVE MODE;
ALTER TABLE platform_config DROP CONSTRAINT media_keys_migrated;
DROP TRIGGER media_archive_deletion ON team_asset_deletion_requests;
DROP TRIGGER media_project_write ON media_projects;
INSERT INTO platform_config(key,value,updated_at)
  SELECT project_key,payload,updated_at FROM media_projects
  UNION ALL
  SELECT 'media:projects:v1',jsonb_agg(project_key ORDER BY seq,project_key),now() FROM media_projects HAVING count(*)>0
  UNION ALL
  SELECT 'media:assets:'||team_id,jsonb_agg(payload ORDER BY seq,asset_id),max(updated_at)
  FROM media_assets GROUP BY team_id;
ALTER TABLE media_project_checks DROP CONSTRAINT media_project_checks_project_key_fkey;
ALTER TABLE media_project_checks ADD CONSTRAINT media_project_checks_project_key_fkey
  FOREIGN KEY (project_key) REFERENCES platform_config(key) ON DELETE CASCADE;

CREATE OR REPLACE FUNCTION wake_media_project_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO media_project_checks(project_key) VALUES (NEW.key)
    ON CONFLICT(project_key) DO UPDATE
        SET due_at = EXCLUDED.due_at, generation = EXCLUDED.generation, backfill = false;
    RETURN NEW;
END;
$$;
CREATE TRIGGER media_project_write AFTER INSERT OR UPDATE OF value ON platform_config
FOR EACH ROW WHEN (NEW.key LIKE 'media:project:%') EXECUTE FUNCTION wake_media_project_check();

-- 已保存的回执平时低频复核，批准删除时只提前检查持有该回执的项目。
CREATE INDEX media_project_archives_idx ON platform_config
    USING gin ((value->'teamAssetArchives') jsonb_path_ops)
    WHERE key LIKE 'media:project:%' AND value ? 'teamAssetArchives';
CREATE OR REPLACE FUNCTION wake_deleted_media_archive() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO media_project_checks(project_key)
        SELECT key FROM platform_config
        WHERE key LIKE 'media:project:%' AND value ? 'teamAssetArchives'
          AND value->>'teamId' = NEW.team_id::text
          AND (value->'teamAssetArchives') @> jsonb_build_array(jsonb_build_object('teamAssetId', NEW.asset_id::text))
    ON CONFLICT(project_key) DO UPDATE
        SET due_at = EXCLUDED.due_at, generation = EXCLUDED.generation, backfill = false;
    RETURN NEW;
END;
$$;
CREATE TRIGGER media_archive_deletion AFTER UPDATE OF status ON team_asset_deletion_requests
FOR EACH ROW WHEN (OLD.status <> 'approved' AND NEW.status = 'approved') EXECUTE FUNCTION wake_deleted_media_archive();

DROP TABLE media_projects, media_assets, media_asset_counts;
DROP FUNCTION count_media_asset_change();
DROP TRIGGER reject_legacy_asset_quota_write ON teams;
DROP FUNCTION reject_legacy_asset_quota_write();
DROP TRIGGER teams_init_asset_quota ON teams;
DROP FUNCTION init_team_asset_quota();
UPDATE teams SET team_asset_used_bytes=q.used_bytes,team_asset_revision=q.revision
  FROM team_asset_quotas q WHERE teams.id=q.team_id;
DROP TABLE team_asset_quotas;

INSERT INTO usage_hourly_rollups AS h
    (bucket_start,requests,input_tokens,output_tokens,cache_read_tokens,cache_creation_tokens,credits_micro,latency_ms_sum)
  SELECT bucket_start,sum(requests),sum(input_tokens),sum(output_tokens),
    sum(cache_read_tokens),sum(cache_creation_tokens),sum(credits_micro),sum(latency_ms_sum)
  FROM usage_hourly_rollup_shards GROUP BY bucket_start
ON CONFLICT (bucket_start) DO UPDATE SET
  requests=h.requests+EXCLUDED.requests,
  input_tokens=h.input_tokens+EXCLUDED.input_tokens,
  output_tokens=h.output_tokens+EXCLUDED.output_tokens,
  cache_read_tokens=h.cache_read_tokens+EXCLUDED.cache_read_tokens,
  cache_creation_tokens=h.cache_creation_tokens+EXCLUDED.cache_creation_tokens,
  credits_micro=h.credits_micro+EXCLUDED.credits_micro,
  latency_ms_sum=h.latency_ms_sum+EXCLUDED.latency_ms_sum;
DROP TABLE usage_hourly_rollup_shards;
DELETE FROM platform_migrations WHERE name >= '0052';
COMMIT;
