/**
 * 信用点计算。内部一律使用整数 micro-credits（1 credit = 100_000_000 micro，即 8 位小数）。
 *
 * 价格按「每 1M token 的 credit 数」表示（与仓库现有模型定价口径一致）：
 *   micro = Σ tokens_i × price_i × (MICRO_CREDITS_PER_CREDIT / 1e6)
 * 价格字符串仍保持 6 位小数；除以 1M token 后换算到 1e-8 credit，需要再乘 100。
 * 名称沿用 micro 只为跨端契约字段兼容，单位已是 1e-8 credit。
 */

export interface ModelPriceRates {
  readonly inputPerMtok: number;
  readonly outputPerMtok: number;
  readonly cacheReadPerMtok: number;
  readonly cacheWritePerMtok: number;
}

export interface UsageTokenCounts {
  readonly inputTokens: number;
  readonly outputTokens: number;
  readonly cacheReadTokens: number;
  readonly cacheCreationTokens: number;
}

export const CREDIT_DECIMALS = 8;
export const MICRO_CREDITS_PER_CREDIT = 100_000_000;

/** 每 1M token 的 credit 单价 → 每 token 的 micro 数的换算系数（1e8 / 1e6 = 100）。 */
const PRICE_PER_MTOK_SCALE = MICRO_CREDITS_PER_CREDIT / 1_000_000;

export function computeUsageMicroCredits(
  usage: UsageTokenCounts,
  rates: ModelPriceRates,
): number {
  const raw =
    usage.inputTokens * rates.inputPerMtok +
    usage.outputTokens * rates.outputPerMtok +
    usage.cacheReadTokens * rates.cacheReadPerMtok +
    usage.cacheCreationTokens * rates.cacheWritePerMtok;
  if (!Number.isFinite(raw) || raw < 0) {
    throw new Error(`非法用量计价输入: ${raw}`);
  }
  return Math.round(raw * PRICE_PER_MTOK_SCALE);
}

/** 请求准入时的预留额：按请求声明的 max_tokens 全额预留输出侧成本。 */
export function estimateMaxMicroCredits(maxOutputTokens: number, outputPerMtok: number): number {
  const raw = Math.max(0, Math.floor(maxOutputTokens)) * outputPerMtok;
  return Math.round(raw * PRICE_PER_MTOK_SCALE);
}

/** micro-credits → 定点 credit 字符串（numeric(18,8) 口径）。 */
export function formatMicroCredits(micro: number): string {
  return (micro / MICRO_CREDITS_PER_CREDIT).toFixed(CREDIT_DECIMALS);
}

export function parseCreditsToMicro(value: string | number): number {
  const numeric = typeof value === "number" ? value : Number.parseFloat(value);
  if (!Number.isFinite(numeric)) {
    throw new Error(`非法 credit 数值: ${String(value)}`);
  }
  return Math.round(numeric * MICRO_CREDITS_PER_CREDIT);
}

export function formatCreditsDisplay(value: string | number): string {
  const numeric = typeof value === "number" ? value : Number.parseFloat(value);
  if (!Number.isFinite(numeric)) return "0";
  return numeric.toLocaleString("en-US", { maximumFractionDigits: 4 });
}
