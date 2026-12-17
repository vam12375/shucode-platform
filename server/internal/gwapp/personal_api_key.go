package gwapp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/netutil"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const billingBindingHeader = "x-mendao-billing-binding"

type modelCaller struct {
	userID           string
	deviceID         string
	deviceLastUsedAt *time.Time
	apiKeyID         string
	clientIP         *string
	// keyLimits 仅个人 API Key 调用方有值；桌面设备调用方保持零值（全部不限）。
	keyLimits store.APIKeyLimits
	team      store.TeamRecord
	policy    *store.TeamPolicyRecord
}

// 批量绑定来自同一存储快照。只在本次目录请求中复用每个供应商的校验结果，不保留明文。
func personalModelEndpoints(deps Deps, bindings []store.ModelProtocolBinding, validKeys map[string]bool) []string {
	var chat, responses bool
	for _, b := range bindings {
		if !b.RouteEnabled || !b.ProviderEnabled || (b.Protocol != store.ProtocolOpenAIChatCompletions && b.Protocol != store.ProtocolOpenAIResponses) {
			continue
		}
		valid, checked := validKeys[b.ProviderID]
		if !checked {
			_, err := decryptProviderKey(deps, &store.UpstreamProviderRecord{APIKeyCiphertext: b.APIKeyCiphertext})
			valid = err == nil
			validKeys[b.ProviderID] = valid
		}
		if valid {
			chat = chat || b.Protocol == store.ProtocolOpenAIChatCompletions
			responses = responses || b.Protocol == store.ProtocolOpenAIResponses
		}
	}
	var endpoints []string
	if chat {
		endpoints = append(endpoints, "/v1/chat/completions")
	}
	if responses {
		endpoints = append(endpoints, "/v1/responses")
	}
	return endpoints
}

func isPersonalAPIKey(token string) bool {
	return strings.HasPrefix(token, crypto.PersonalAPIKeyPrefix)
}

func personalAPIKeyInvalid(c *gin.Context, respond errorResponder) {
	respond(c, 401, "authentication_error", "个人 API Key 无效、已吊销或已过期")
}

func validatePersonalAPIKeyRequest(c *gin.Context, spec protocolSpec, body map[string]json.RawMessage) bool {
	if raw := bytes.TrimSpace(body["background"]); len(raw) > 0 && !bytes.Equal(raw, bNull) && !bytes.Equal(raw, bFalse) {
		spec.errorResponse(c, 400, "invalid_request_error", "个人 API Key 仅支持前台请求")
		return false
	}
	switch spec.routePath {
	case "/v1/responses":
		if !responsesReferencesUpstreamState(body) {
			return true
		}
	case "/v1/chat/completions":
		if !chatReferencesUpstreamState(body) {
			return true
		}
	}
	spec.errorResponse(c, 400, "invalid_request_error", "个人 API Key 请在当前请求中提供内容，避免引用上游已保存的对象")
	return false
}

// 供应商凭据由网关共用，无法用于校验已保存对象的个人所有权。
func responsesReferencesUpstreamState(body map[string]json.RawMessage) bool {
	if rawNonNull(body["previous_response_id"]) || rawNonNull(body["conversation"]) || rawNonNull(body["prompt"]) {
		return true
	}
	// 逐项解析以兼容异构协议数据。单个字段类型异常时仍须校验同批的其他条目。
	for _, raw := range rawJSONArray(body["input"]) {
		item, _ := rawJSONObject(raw)
		if kind, _ := readRawString(item["type"]); kind == "item_reference" || rawNonNull(item["file_id"]) {
			return true
		}
		for _, field := range []string{"content", "output"} {
			for _, rawPart := range rawJSONArray(item[field]) {
				part, _ := rawJSONObject(rawPart)
				if rawNonNull(part["file_id"]) {
					return true
				}
			}
		}
	}
	for _, raw := range rawJSONArray(body["tools"]) {
		tool, _ := rawJSONObject(raw)
		switch kind, _ := readRawString(tool["type"]); kind {
		case "file_search":
			return true
		case "code_interpreter":
			containerRaw := bytes.TrimSpace(tool["container"])
			if len(containerRaw) > 0 && containerRaw[0] == '"' {
				return true
			}
			container, _ := rawJSONObject(containerRaw)
			if rawNonNull(container["file_ids"]) {
				return true
			}
		case "image_generation":
			mask, _ := rawJSONObject(tool["input_image_mask"])
			if rawNonNull(mask["file_id"]) {
				return true
			}
		case "shell":
			environment, _ := rawJSONObject(tool["environment"])
			if rawNonNull(environment["container_id"]) || rawNonNull(environment["file_ids"]) {
				return true
			}
		}
	}
	return false
}

func chatReferencesUpstreamState(body map[string]json.RawMessage) bool {
	msgRaw := body["messages"]
	if !possiblyContainsJSONMarker(msgRaw, `"audio"`, `"file_id"`) {
		return false
	}
	for _, raw := range rawJSONArray(msgRaw) {
		message, _ := rawJSONObject(raw)
		audio, _ := rawJSONObject(message["audio"])
		if rawNonNull(audio["id"]) {
			return true
		}
		for _, rawPart := range rawJSONArray(message["content"]) {
			part, _ := rawJSONObject(rawPart)
			file, _ := rawJSONObject(part["file"])
			if rawNonNull(file["file_id"]) {
				return true
			}
		}
	}
	return false
}

func rawJSONArray(raw json.RawMessage) []json.RawMessage {
	var items []json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &items) == nil {
		return items
	}
	return nil
}

func authenticateModelCaller(c *gin.Context, deps Deps, respond errorResponder, allowsPersonalKey bool) (modelCaller, bool) {
	token := readGatewayToken(c.Request)
	if isPersonalAPIKey(token) {
		if !allowsPersonalKey {
			respond(c, 403, "permission_error", "此接口不支持个人 API Key")
			return modelCaller{}, false
		}
		return authenticatePersonalAPIKey(c, deps, respond, token)
	}
	device, user, ok := authenticate(c.Request, deps, respond, c)
	if !ok {
		return modelCaller{}, false
	}
	membership, policy, ok := resolveGatewayTeam(c, deps, user.ID, device, respond)
	if !ok {
		return modelCaller{}, false
	}
	return modelCaller{
		userID:           user.ID,
		deviceID:         device.ID,
		deviceLastUsedAt: device.LastUsedAt,
		team:             membership.Team,
		policy:           policy,
	}, true
}

func authenticatePersonalAPIKey(c *gin.Context, deps Deps, respond errorResponder, token string) (modelCaller, bool) {
	ctx := c.Request.Context()
	key, err := deps.Store.FindAPIKeyByHash(ctx, crypto.HashToken(token))
	if err != nil {
		deps.Logger.Error("个人 API Key 查询失败", "error", err)
		respond(c, 500, "api_error", "网关内部错误")
		return modelCaller{}, false
	}
	if key == nil || !key.ActiveAt(deps.Now()) {
		personalAPIKeyInvalid(c, respond)
		return modelCaller{}, false
	}
	clientIP := clientIPOf(c, deps)
	if !apiKeyIPAllowed(key.APIKeyLimits, clientIP) {
		respond(c, 403, "permission_error", "当前来源 IP 不在该密钥允许范围内")
		return modelCaller{}, false
	}
	// 消费归属由签发时固定的个人账户确定。桌面会话与媒体分析凭据不能改变计费路径。
	_, hasBinding := c.Request.Header[http.CanonicalHeaderKey(billingBindingHeader)]
	_, hasAnalysis := c.Request.Header[http.CanonicalHeaderKey(media.AnalysisScopeHeader)]
	if hasBinding || hasAnalysis {
		respond(c, 403, "permission_error", "个人 API Key 不支持桌面消费或媒体分析请求头")
		return modelCaller{}, false
	}
	user, err := deps.Store.FindUserByID(ctx, key.UserID)
	if err != nil {
		deps.Logger.Error("个人 API Key 持有人查询失败", "error", err)
		respond(c, 500, "api_error", "网关内部错误")
		return modelCaller{}, false
	}
	if user == nil || user.DisabledAt != nil {
		personalAPIKeyInvalid(c, respond)
		return modelCaller{}, false
	}
	account, err := deps.Store.GetPersonalAccount(ctx, key.UserID)
	if err != nil {
		deps.Logger.Error("个人 API Key 账本查询失败", "error", err)
		respond(c, 500, "api_error", "网关内部错误")
		return modelCaller{}, false
	}
	if account == nil || account.ID != key.BillingAccountID {
		personalAPIKeyInvalid(c, respond)
		return modelCaller{}, false
	}
	if account.DisabledAt != nil {
		respond(c, 403, "permission_error", "个人消费账户不可用")
		return modelCaller{}, false
	}
	policy, err := deps.getTeamPolicy(ctx, account.ID)
	if err != nil {
		deps.Logger.Error("个人消费账户策略查询失败", "error", err)
		respond(c, 500, "api_error", "网关内部错误")
		return modelCaller{}, false
	}
	return modelCaller{
		userID:    key.UserID,
		apiKeyID:  key.ID,
		clientIP:  clientIP,
		keyLimits: key.APIKeyLimits,
		team:      *account,
		policy:    policy,
	}, true
}

// apiKeyIPAllowed 先判黑名单，再判白名单；白名单非空时无法确定来源 IP 也拒绝。
func apiKeyIPAllowed(limits store.APIKeyLimits, clientIP *string) bool {
	if len(limits.IPAllowlist) == 0 && len(limits.IPBlocklist) == 0 {
		return true
	}
	if clientIP == nil {
		return len(limits.IPAllowlist) == 0
	}
	if netutil.IPListContains(limits.IPBlocklist, *clientIP) {
		return false
	}
	return len(limits.IPAllowlist) == 0 || netutil.IPListContains(limits.IPAllowlist, *clientIP)
}

// apiKeyModelAllowed：空名单不限制；名单项按模型 ID 精确匹配。
func apiKeyModelAllowed(limits store.APIKeyLimits, modelID string) bool {
	if len(limits.AllowedModels) == 0 {
		return true
	}
	for _, allowed := range limits.AllowedModels {
		if allowed == modelID {
			return true
		}
	}
	return false
}
