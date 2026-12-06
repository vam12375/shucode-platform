-- credit 精度由 6 位小数扩到 8 位：1 credit 由 1_000_000 单位变为 100_000_000 单位。
-- 沿用 *_micro 列名与 JSON 字段名以保持跨端契约不变，但单位已是 1e-8 credit。
-- 因此：
--   1. 所有存储 credit 金额的整数（*_micro / *Micro）一次性 ×100；
--   2. 账本金额的 numeric(18,6) 列放宽为 numeric(18,8)，数值本身不变；
--   3. 单价（每百万 token 的 credit 数）与倍率仍是 numeric(18,6)，不属于账本金额，保持不动；
--   4. 与单位绑定的 CHECK 约束随之重写。
-- 上线前必须停止 api / gateway 并等待在途请求结算：迁移期间若仍有写入，会按旧单位落库。
-- 回退需手工 ÷100 且会丢失第 7、8 位小数，不提供自动回退。

-- ---- 递归缩放 JSON 里的金额字段：键名含 "Micro"（含 MicroPerMillion）或恰为 "micro" ----
CREATE FUNCTION pg_temp.scale_credit_json(v jsonb) RETURNS jsonb
LANGUAGE plpgsql AS $$
DECLARE
  result jsonb;
  item record;
BEGIN
  IF v IS NULL THEN
    RETURN NULL;
  END IF;
  IF jsonb_typeof(v) = 'object' THEN
    result := '{}'::jsonb;
    FOR item IN SELECT key, value FROM jsonb_each(v) LOOP
      IF jsonb_typeof(item.value) = 'number' AND (item.key LIKE '%Micro%' OR item.key = 'micro') THEN
        result := result || jsonb_build_object(item.key, to_jsonb((item.value #>> '{}')::numeric * 100));
      ELSE
        result := result || jsonb_build_object(item.key, pg_temp.scale_credit_json(item.value));
      END IF;
    END LOOP;
    RETURN result;
  ELSIF jsonb_typeof(v) = 'array' THEN
    SELECT COALESCE(jsonb_agg(pg_temp.scale_credit_json(e.value) ORDER BY e.ord), '[]'::jsonb)
      INTO result
      FROM jsonb_array_elements(v) WITH ORDINALITY AS e(value, ord);
    RETURN result;
  END IF;
  RETURN v;
END $$;

-- ---- 与单位绑定的约束先删，数据换算后重建 ----
DO $$
DECLARE c record;
BEGIN
  FOR c IN
    SELECT conname FROM pg_constraint
    WHERE conrelid = 'payment_orders'::regclass AND contype = 'c'
      AND (pg_get_constraintdef(oid) LIKE '%amount_fen * 10000%'
        OR pg_get_constraintdef(oid) LIKE '%99999999999999%')
  LOOP
    EXECUTE format('ALTER TABLE payment_orders DROP CONSTRAINT %I', c.conname);
  END LOOP;
  FOR c IN
    SELECT conname FROM pg_constraint
    WHERE conrelid = 'team_policies'::regclass AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%canvas_tool_max_quote_micro%'
  LOOP
    EXECUTE format('ALTER TABLE team_policies DROP CONSTRAINT %I', c.conname);
  END LOOP;
END $$;

-- ---- 整数金额 ×100 ----
UPDATE usage_records SET
  credits_micro = credits_micro * 100,
  price_snapshot = pg_temp.scale_credit_json(price_snapshot);
UPDATE usage_hourly_rollups SET credits_micro = credits_micro * 100;
UPDATE pending_settlements SET
  credits_micro = credits_micro * 100,
  price_snapshot = pg_temp.scale_credit_json(price_snapshot);
-- credit_micro 与 package_snapshot.creditMicro 在同一语句内同步变更，满足 0035 的快照一致约束。
UPDATE payment_orders SET
  credit_micro = credit_micro * 100,
  package_snapshot = pg_temp.scale_credit_json(package_snapshot);
UPDATE team_policies SET canvas_tool_max_quote_micro = canvas_tool_max_quote_micro * 100
  WHERE canvas_tool_max_quote_micro IS NOT NULL;
UPDATE personal_api_keys SET
  quota_micro = quota_micro * 100,
  window_5h_micro = window_5h_micro * 100,
  window_1d_micro = window_1d_micro * 100,
  window_7d_micro = window_7d_micro * 100;
UPDATE gateway_background_generations SET record_template = pg_temp.scale_credit_json(record_template);
-- 媒体目录、项目、素材、参考价、DeepSeek 工具价、支付套餐等配置均存于 platform_config。
UPDATE platform_config SET value = pg_temp.scale_credit_json(value);

-- ---- numeric 账本列：数值不变，仅放宽到 8 位小数 ----
ALTER TABLE teams
  ALTER COLUMN quota_credits TYPE numeric(18, 8),
  ALTER COLUMN used_credits TYPE numeric(18, 8),
  ALTER COLUMN reserved_credits TYPE numeric(18, 8);
ALTER TABLE team_quota_adjustments
  ALTER COLUMN old_quota_credits TYPE numeric(18, 8),
  ALTER COLUMN new_quota_credits TYPE numeric(18, 8);
ALTER TABLE quota_reservations ALTER COLUMN reserved_credits TYPE numeric(18, 8);
ALTER TABLE team_members ALTER COLUMN monthly_budget_credits TYPE numeric(18, 8);
ALTER TABLE team_policies
  ALTER COLUMN daily_budget_credits TYPE numeric(18, 8),
  ALTER COLUMN monthly_budget_credits TYPE numeric(18, 8);
ALTER TABLE team_quota_requests ALTER COLUMN amount_credits TYPE numeric(18, 8);

-- ---- 重建与单位绑定的约束：1 分 = 0.01 credit = 1_000_000 单位 ----
-- amount_fen 上限随单位收紧：1 分 = 1_000_000 单位，须保证 amount_fen * 1000000 不溢出 bigint 且不超过
-- 服务端 maxCreditFieldMicro（999_999_999_999_999_999），即 amount_fen <= 999_999_999_999。
ALTER TABLE payment_orders
  ADD CONSTRAINT payment_orders_amount_fen_check CHECK (amount_fen > 0 AND amount_fen <= 999999999999);
ALTER TABLE payment_orders
  ADD CONSTRAINT payment_orders_credit_micro_check CHECK (credit_micro = amount_fen * 1000000);
-- Canvas 单次媒体报价上限：原 1e12 单位（100 万 credit）按单位 ×100，数值含义不变。
ALTER TABLE team_policies
  ADD CONSTRAINT team_policies_canvas_tool_max_quote_micro_check
  CHECK (canvas_tool_max_quote_micro BETWEEN 0 AND 100000000000000);

DROP FUNCTION pg_temp.scale_credit_json(jsonb);
