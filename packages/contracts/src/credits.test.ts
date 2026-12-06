import { describe, expect, it } from "vitest";
import {
  computeUsageMicroCredits,
  estimateMaxMicroCredits,
  formatCreditsDisplay,
  formatMicroCredits,
  parseCreditsToMicro,
} from "./credits.js";

describe("credits", () => {
  it("按模型单价计算 micro-credits", () => {
    const micro = computeUsageMicroCredits(
      { inputTokens: 1000, outputTokens: 500, cacheReadTokens: 0, cacheCreationTokens: 0 },
      { inputPerMtok: 3, outputPerMtok: 15, cacheReadPerMtok: 0.3, cacheWritePerMtok: 3.75 },
    );
    expect(micro).toBe(1_050_000);
  });

  it("缓存读写按各自单价计价", () => {
    const micro = computeUsageMicroCredits(
      { inputTokens: 1_000_000, outputTokens: 0, cacheReadTokens: 1_000_000, cacheCreationTokens: 1_000_000 },
      { inputPerMtok: 3, outputPerMtok: 15, cacheReadPerMtok: 0.3, cacheWritePerMtok: 3.75 },
    );
    expect(micro).toBe(705_000_000);
  });

  it("预留估算按 max_tokens × 输出单价", () => {
    expect(estimateMaxMicroCredits(4096, 15)).toBe(6_144_000);
    expect(estimateMaxMicroCredits(-5, 15)).toBe(0);
  });

  it("micro 与定点字符串互转", () => {
    expect(formatMicroCredits(1_050_000)).toBe("0.01050000");
    expect(parseCreditsToMicro("0.01050000")).toBe(1_050_000);
    // 第 7、8 位小数必须保留：1 单位 = 1e-8 credit。
    expect(formatMicroCredits(1)).toBe("0.00000001");
    expect(parseCreditsToMicro("0.12345678")).toBe(12_345_678);
    expect(formatCreditsDisplay("1000.5")).toBe("1,000.5");
  });
});
