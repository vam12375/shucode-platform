-- 旧网关仍按 bucket_start 做 ON CONFLICT，聚合视图不允许这种写入。
-- 保留原表和历史桶。PG 父表查询同时读子表，而唯一约束只作用于本表；
-- 两版趋势查询都按时段 SUM，新写入只落一个分片，不能再复制历史桶。
CREATE TABLE usage_hourly_rollup_shards (
  shard_id smallint NOT NULL CHECK (shard_id >= 0 AND shard_id < 32),
  PRIMARY KEY (bucket_start, shard_id)
) INHERITS (usage_hourly_rollups) WITH (fillfactor = 80);
