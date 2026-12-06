package apiapp

import (
	"math"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/credits"
	"github.com/vam12375/shucode-platform/server/internal/netutil"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

// 个人密钥限制字段的请求名。额度类以 credits 十进制字符串或数字传入，null 表示不限。
var apiKeyLimitFields = []string{
	"quotaCredits", "window5hCredits", "window1dCredits", "window7dCredits",
	"concurrencyLimit", "ipAllowlist", "ipBlocklist", "allowedModels",
}

const maxAPIKeyListItems = 100

// parseAPIKeyCredits 解析 credits 额度；返回 nil 表示不限（null）。
func parseAPIKeyCredits(value any) (*int64, bool) {
	switch v := value.(type) {
	case nil:
		return nil, true
	case string:
		micro, err := credits.ParseCreditsToMicro(v)
		if err != nil || micro <= 0 {
			return nil, false
		}
		return &micro, true
	case float64:
		// 根因：精度扩到 8 位后 1e12 credit × 1e8 = 1e20 会溢出 int64（上限约 9.2e18）。
		// 上限与整数部分最多 10 位的账本约定一致（9_999_999_999 credit ≈ 1e18 单位）。
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v >= 1e10 {
			return nil, false
		}
		micro := int64(math.Round(v * float64(credits.MicroCreditsPerCredit)))
		if micro <= 0 {
			return nil, false
		}
		return &micro, true
	}
	return nil, false
}

func parseStringList(value any, normalize func(string) (string, bool)) ([]string, bool) {
	if value == nil {
		return []string{}, true
	}
	items, ok := value.([]any)
	if !ok || len(items) > maxAPIKeyListItems {
		return nil, false
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		text, ok = normalize(text)
		if !ok {
			return nil, false
		}
		if !seen[text] {
			seen[text] = true
			out = append(out, text)
		}
	}
	return out, true
}

func normalizeModelID(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 200 || strings.ContainsAny(value, "\r\n\t") {
		return "", false
	}
	return value, true
}

// applyAPIKeyLimits 把请求体里出现的限制字段叠加到 base 上：字段缺省保持原值，null 清除限制。
// 校验失败时返回面向用户的中文原因。
func applyAPIKeyLimits(body map[string]any, base store.APIKeyLimits) (store.APIKeyLimits, string) {
	limits := store.APIKeyLimits{}
	limits = base
	for _, item := range []struct {
		field  string
		target **int64
		label  string
	}{
		{"quotaCredits", &limits.QuotaMicro, "总额度"},
		{"window5hCredits", &limits.Window5hMicro, "5 小时限额"},
		{"window1dCredits", &limits.Window1dMicro, "1 天限额"},
		{"window7dCredits", &limits.Window7dMicro, "7 天限额"},
	} {
		if raw, present := body[item.field]; present {
			parsed, ok := parseAPIKeyCredits(raw)
			if !ok {
				return base, item.label + "须为大于 0 的 credits 数值，不限制请传 null"
			}
			*item.target = parsed
		}
	}
	if raw, present := body["concurrencyLimit"]; present {
		n, ok := raw.(float64)
		if raw == nil {
			n, ok = 0, true
		}
		if !ok || n < 0 || n > 1000 || n != math.Trunc(n) {
			return base, "并发上限须为 0 至 1000 的整数，0 表示不限"
		}
		limits.ConcurrencyLimit = int64(n)
	}
	for _, item := range []struct {
		field     string
		target    *[]string
		label     string
		normalize func(string) (string, bool)
	}{
		{"ipAllowlist", &limits.IPAllowlist, "IP 白名单", netutil.NormalizeIPListEntry},
		{"ipBlocklist", &limits.IPBlocklist, "IP 黑名单", netutil.NormalizeIPListEntry},
		{"allowedModels", &limits.AllowedModels, "模型白名单", normalizeModelID},
	} {
		if raw, present := body[item.field]; present {
			list, ok := parseStringList(raw, item.normalize)
			if !ok {
				return base, item.label + "格式不合法（最多 100 项；IP 须为地址或 CIDR）"
			}
			*item.target = list
		}
	}
	return limits, ""
}

func apiKeyLimitsPublic(l store.APIKeyLimits) gin.H {
	micro := func(v *int64) any {
		if v == nil {
			return nil
		}
		return credits.FormatMicroCredits(*v)
	}
	nonNil := func(v []string) []string {
		if v == nil {
			return []string{}
		}
		return v
	}
	return gin.H{
		"quotaCredits": micro(l.QuotaMicro), "window5hCredits": micro(l.Window5hMicro),
		"window1dCredits": micro(l.Window1dMicro), "window7dCredits": micro(l.Window7dMicro),
		"concurrencyLimit": l.ConcurrencyLimit,
		"ipAllowlist":      nonNil(l.IPAllowlist), "ipBlocklist": nonNil(l.IPBlocklist),
		"allowedModels": nonNil(l.AllowedModels),
	}
}
