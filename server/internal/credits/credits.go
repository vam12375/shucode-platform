// Package credits:packages/contracts/src/credits.ts 的镜像。
// 内部一律整数 micro-credits(1 credit = 100_000_000 单位,即 8 位小数;v0.126 起由 6 位扩到 8 位,
// 沿用 "micro" 命名只为保持跨端字段名不变,单位已是 1e-8 credit);价格按「每 1M token
// 的 credit 数」,计价乘积由 float64 承载后四舍五入——必须与 TS 的 Number 语义
// 逐位一致,否则同一请求在两套后端下结算出的费用会漂移。
package credits

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

const MicroCreditsPerCredit = 100_000_000

// CreditDecimals 是 credit 定点字符串的小数位数，必须与 MicroCreditsPerCredit 的 10 的幂一致。
const CreditDecimals = 8

// pricePerMtokScale：价格按「每 1M token 的 credit 数」，token×价格 得到 credit×1e6，
// 换成 1e-8 单位后须再乘 MicroCreditsPerCredit/1e6。
const pricePerMtokScale = float64(MicroCreditsPerCredit) / 1_000_000
const maxInt64Value = int64(1<<63 - 1)
const minInt64Value = int64(-1 << 63)

type ModelPriceRates struct {
	InputPerMtok      float64
	OutputPerMtok     float64
	CacheReadPerMtok  float64
	CacheWritePerMtok float64
}

type UsageTokenCounts struct {
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
}

func ComputeUsageMicroCredits(usage UsageTokenCounts, rates ModelPriceRates) (int64, error) {
	if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.CacheReadTokens < 0 || usage.CacheCreationTokens < 0 {
		return 0, fmt.Errorf("用量 token 数不能为负数")
	}
	if !validRates(rates) {
		return 0, fmt.Errorf("模型单价无效")
	}
	raw := (float64(usage.InputTokens)*rates.InputPerMtok +
		float64(usage.OutputTokens)*rates.OutputPerMtok +
		float64(usage.CacheReadTokens)*rates.CacheReadPerMtok +
		float64(usage.CacheCreationTokens)*rates.CacheWritePerMtok) * pricePerMtokScale
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
		return 0, fmt.Errorf("非法用量计价输入: %v", raw)
	}
	return round(raw), nil
}

// 请求准入预留:按请求声明的 max_tokens 全额预留输出侧成本。
func EstimateMaxMicroCredits(maxOutputTokens int64, outputPerMtok float64) int64 {
	if math.IsNaN(outputPerMtok) || math.IsInf(outputPerMtok, 0) || outputPerMtok < 0 {
		return maxInt64Value
	}
	raw := math.Max(0, math.Floor(float64(maxOutputTokens))) * outputPerMtok * pricePerMtokScale
	return round(raw)
}

// EstimateReservationMicroCredits:准入预留同时覆盖输入估算与输出上限，
// 避免只预留输出导致输入成本完全不受准入额度约束。
func EstimateReservationMicroCredits(inputTokens, outputTokens int64, rates ModelPriceRates) int64 {
	if !validRates(rates) {
		return maxInt64Value
	}
	inputRate := math.Max(rates.InputPerMtok, math.Max(rates.CacheReadPerMtok, rates.CacheWritePerMtok))
	raw := (math.Max(0, math.Floor(float64(inputTokens)))*inputRate +
		math.Max(0, math.Floor(float64(outputTokens)))*rates.OutputPerMtok) * pricePerMtokScale
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
		return maxInt64Value
	}
	return round(raw)
}

func validRates(rates ModelPriceRates) bool {
	return !math.IsNaN(rates.InputPerMtok) && !math.IsInf(rates.InputPerMtok, 0) && rates.InputPerMtok >= 0 &&
		!math.IsNaN(rates.OutputPerMtok) && !math.IsInf(rates.OutputPerMtok, 0) && rates.OutputPerMtok >= 0 &&
		!math.IsNaN(rates.CacheReadPerMtok) && !math.IsInf(rates.CacheReadPerMtok, 0) && rates.CacheReadPerMtok >= 0 &&
		!math.IsNaN(rates.CacheWritePerMtok) && !math.IsInf(rates.CacheWritePerMtok, 0) && rates.CacheWritePerMtok >= 0
}

// FormatMicroCredits:micro → 定点 credit 字符串(numeric(18,8) 口径,8 位小数)。
// 与 TS 的整型拆分实现等价(无浮点误差)。
func FormatMicroCredits(micro int64) string {
	var buf [32]byte
	out := buf[:0]
	var abs uint64
	if micro < 0 {
		out = append(out, '-')
		abs = uint64(-(micro + 1)) + 1
	} else {
		abs = uint64(micro)
	}
	whole := abs / MicroCreditsPerCredit
	frac := abs % MicroCreditsPerCredit
	out = strconv.AppendUint(out, whole, 10)
	out = append(out, '.')
	var fracBuf [CreditDecimals]byte
	for i := CreditDecimals - 1; i >= 0; i-- {
		fracBuf[i] = byte('0' + frac%10)
		frac /= 10
	}
	out = append(out, fracBuf[:]...)
	return string(out)
}

// parseFixedDecimalMicro 针对无科学计数法、整数位 <= 10 且小数位 <= 8 的常见定点小数走零分配整数快路径。
func parseFixedDecimalMicro(v string) (int64, bool) {
	if len(v) == 0 {
		return 0, false
	}
	i := 0
	neg := false
	if v[0] == '-' {
		neg = true
		i = 1
	} else if v[0] == '+' {
		i = 1
	}
	if i >= len(v) {
		return 0, false
	}
	var whole int64
	var frac int64
	intDigits := 0
	fracDigits := 0
	seenDot := false
	seenDigit := false
	for ; i < len(v); i++ {
		c := v[i]
		if c >= '0' && c <= '9' {
			seenDigit = true
			d := int64(c - '0')
			if !seenDot {
				if whole != 0 || d != 0 {
					intDigits++
					if intDigits > 10 {
						return 0, false
					}
					whole = whole*10 + d
				}
			} else {
				fracDigits++
				if fracDigits > CreditDecimals {
					return 0, false
				}
				frac = frac*10 + d
			}
		} else if c == '.' && !seenDot {
			seenDot = true
		} else {
			return 0, false
		}
	}
	if !seenDigit {
		return 0, false
	}
	for fracDigits < CreditDecimals {
		frac *= 10
		fracDigits++
	}
	micro := whole*MicroCreditsPerCredit + frac
	if neg {
		return -micro, true
	}
	return micro, true
}

// ParseCreditsToMicro 使用十进制定点运算，避免浮点在大额余额上丢失 micro 精度。
func ParseCreditsToMicro(value string) (int64, error) {
	v := strings.TrimSpace(value)
	invalid := func() (int64, error) { return 0, fmt.Errorf("非法或溢出 credit 数值") }
	if len(v) == 0 || len(v) > 128 {
		return invalid()
	}
	if micro, ok := parseFixedDecimalMicro(v); ok {
		return micro, nil
	}
	for _, c := range v {
		if !(c >= '0' && c <= '9') && !strings.ContainsRune("+-.eE", c) {
			return invalid()
		}
	}
	if i := strings.IndexAny(v, "eE"); i >= 0 {
		exponent, err := strconv.Atoi(v[i+1:])
		if err != nil || exponent < -100 || exponent > 100 {
			return invalid()
		}
	}
	amount, ok := new(big.Rat).SetString(v)
	if !ok {
		return invalid()
	}
	amount.Mul(amount, big.NewRat(MicroCreditsPerCredit, 1))
	// 与 Math.round 一致：floor(x + 0.5)，负数也不能使用截断或远离零舍入。
	amount.Add(amount, big.NewRat(1, 2))
	q, r := new(big.Int), new(big.Int)
	q.QuoRem(amount.Num(), amount.Denom(), r)
	if r.Sign() < 0 {
		q.Sub(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return invalid()
	}
	return q.Int64(), nil
}

// round 复刻 Math.round:半数向上(Floor(x+0.5)),与 Go 的 math.Round
// (半数远离零)和 RoundToEven 都不同,负数侧行为也必须一致。
func round(f float64) int64 {
	if f >= float64(maxInt64Value) {
		return maxInt64Value
	}
	if f <= float64(minInt64Value) {
		return minInt64Value
	}
	return int64(math.Floor(f + 0.5))
}
