-- 回填与切换在同一事务完成，避免复制之后到初始化触发器安装之间漏掉并发团队。
LOCK TABLE teams IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE team_asset_quotas (
  team_id uuid PRIMARY KEY REFERENCES teams (id) ON DELETE CASCADE,
  used_bytes bigint NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
  revision bigint NOT NULL DEFAULT 0
) WITH (fillfactor = 80);

INSERT INTO team_asset_quotas (team_id, used_bytes, revision)
SELECT id, team_asset_used_bytes, team_asset_revision
FROM teams
ON CONFLICT (team_id) DO NOTHING;

-- 保证后续无论通过应用代码还是测试/迁移直接插入 teams，都自动初始化对应的 team_asset_quotas 行。
CREATE FUNCTION init_team_asset_quota() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO team_asset_quotas (team_id, used_bytes, revision)
  VALUES (NEW.id, NEW.team_asset_used_bytes, NEW.team_asset_revision)
  ON CONFLICT (team_id) DO NOTHING;
  RETURN NEW;
END;
$$;

CREATE TRIGGER teams_init_asset_quota
AFTER INSERT ON teams
FOR EACH ROW EXECUTE FUNCTION init_team_asset_quota();
