package gwapp

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/credits"
)

// handleKeyAccount 是个人 API Key 的自助查询：返回账户余额、密钥限制与已用额度。
// 仅个人 API Key 可调用；桌面设备凭据不适用。响应不含任何凭据或上游信息。
func handleKeyAccount(c *gin.Context, deps Deps) {
	caller, ok := authenticateModelCaller(c, deps, openAIError, true)
	if !ok {
		return
	}
	if caller.apiKeyID == "" {
		openAIError(c, 403, "permission_error", "此接口仅支持个人 API Key")
		return
	}
	ctx := c.Request.Context()
	key, err := deps.Store.FindAPIKeyForUser(ctx, caller.userID, caller.apiKeyID)
	if err != nil || key == nil {
		if err != nil {
			deps.Logger.Error("个人 API Key 自助查询失败", "error", err)
		}
		openAIError(c, 500, "api_error", "网关内部错误")
		return
	}
	totals, err := deps.Store.SumAPIKeyUsage(ctx, caller.apiKeyID, deps.Now())
	if err != nil {
		deps.Logger.Error("个人 API Key 用量汇总失败", "error", err)
		openAIError(c, 500, "api_error", "网关内部错误")
		return
	}
	team := caller.team
	var remaining any
	if !team.Unlimited {
		quota, e1 := credits.ParseCreditsToMicro(team.QuotaCredits)
		used, e2 := credits.ParseCreditsToMicro(team.UsedCredits)
		if e1 == nil && e2 == nil {
			remaining = credits.FormatMicroCredits(quota - used)
		}
	}
	format := func(v *int64) any {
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
	c.JSON(http.StatusOK, gin.H{
		"object":    "account",
		"unlimited": team.Unlimited,
		// credits 为已结算余额，可为负（并发已受理费用完整入账）；无限额度账户为 null。
		"balance": gin.H{"credits": remaining, "used": team.UsedCredits},
		"key": gin.H{
			"id": key.ID, "name": key.Name, "expires_at": key.ExpiresAt, "created_at": key.CreatedAt,
			"usage": gin.H{
				"total":     credits.FormatMicroCredits(totals.TotalMicro),
				"window_5h": credits.FormatMicroCredits(totals.Window5hMicro),
				"window_1d": credits.FormatMicroCredits(totals.Window1dMicro),
				"window_7d": credits.FormatMicroCredits(totals.Window7dMicro),
			},
			"limits": gin.H{
				"quota": format(key.QuotaMicro), "window_5h": format(key.Window5hMicro),
				"window_1d": format(key.Window1dMicro), "window_7d": format(key.Window7dMicro),
				"concurrency": key.ConcurrencyLimit, "ip_allowlist": nonNil(key.IPAllowlist),
				"ip_blocklist": nonNil(key.IPBlocklist), "allowed_models": nonNil(key.AllowedModels),
			},
		},
	})
}

var gatewayPathSuffixes = []string{"/messages", "/chat/completions", "/responses", "/models", "/account"}

// canonicalGatewayPath 折叠重复的 /v1 前缀（/v1/v1/messages），并为缺失 /v1 的
// 已知协议路径补全前缀（/messages）。只改写路径，不影响鉴权、限流、计费与日志口径。
func canonicalGatewayPath(path string) (string, bool) {
	p := path
	for strings.HasPrefix(p, "/v1/v1/") || p == "/v1/v1" {
		p = p[len("/v1"):]
	}
	if p != "/v1" && !strings.HasPrefix(p, "/v1/") {
		for _, suffix := range gatewayPathSuffixes {
			if p == suffix || strings.HasPrefix(p, suffix+"/") {
				p = "/v1" + p
				break
			}
		}
	}
	return p, p != path
}

// gatewayPathFallback 在路由未命中时尝试规范化后重新分发；路径未变化则保持默认 404。
func gatewayPathFallback(app *gin.Engine) gin.HandlerFunc {
	return func(c *gin.Context) {
		canonical, changed := canonicalGatewayPath(c.Request.URL.Path)
		if !changed {
			return
		}
		c.Request.URL.Path = canonical
		c.Request.URL.RawPath = ""
		app.HandleContext(c)
	}
}
