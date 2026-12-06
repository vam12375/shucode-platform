package media

import "github.com/vam12375/shucode-platform/server/internal/credits"

// 媒体价格与报价上限以 credit 为口径定义，再换算为 micro。
// 根因：credit 精度由 6 位扩到 8 位后 1 credit = 1e8 micro，原先写死的 100_000_000 / 1_000_000_000
// 会把「100 credit」「1000 credit」悄悄收紧为 1 / 10 credit，合法价格被拒绝；改为随精度常量缩放。
const (
	// maxMediaUnitPriceMicro 是单价、成本价与分档价的上限（100 credit）。
	maxMediaUnitPriceMicro int64 = 100 * credits.MicroCreditsPerCredit
	// maxMediaTokenRateMicro 是每百万 token 的售价/成本上限（1000 credit）。
	maxMediaTokenRateMicro int64 = 1000 * credits.MicroCreditsPerCredit
	// maxMediaQuoteMicro 是单次生成报价总额上限（1000 credit）。
	maxMediaQuoteMicro int64 = 1000 * credits.MicroCreditsPerCredit
)
