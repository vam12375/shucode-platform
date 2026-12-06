-- 个人 API 密钥级限制。NULL 表示不限；金额单位与 usage_records.credits_micro 一致。
-- 额度与滑动窗口限额在存储准入事务中按已结算 usage_records 汇总判断，不预留、不冻结。
ALTER TABLE personal_api_keys
  ADD COLUMN quota_micro bigint CHECK (quota_micro IS NULL OR quota_micro > 0),
  ADD COLUMN window_5h_micro bigint CHECK (window_5h_micro IS NULL OR window_5h_micro > 0),
  ADD COLUMN window_1d_micro bigint CHECK (window_1d_micro IS NULL OR window_1d_micro > 0),
  ADD COLUMN window_7d_micro bigint CHECK (window_7d_micro IS NULL OR window_7d_micro > 0),
  ADD COLUMN concurrency_limit integer NOT NULL DEFAULT 0 CHECK (concurrency_limit BETWEEN 0 AND 1000),
  ADD COLUMN ip_allowlist text[] NOT NULL DEFAULT '{}',
  ADD COLUMN ip_blocklist text[] NOT NULL DEFAULT '{}',
  ADD COLUMN allowed_models text[] NOT NULL DEFAULT '{}';
