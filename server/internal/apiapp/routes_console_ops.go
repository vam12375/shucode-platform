package apiapp

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/netguard"
	"github.com/vam12375/shucode-platform/server/internal/pricing"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

// console.ts 运维面:上游供应商 / 定价库 / 平台配置 / 用量 / 设备 / 审计。

const (
	providerTestTimeoutMs     = 30_000
	upstreamModelListTimeout  = 15_000
	anthropicVersionFallback  = "2023-06-01"
	maxProviderModelsBodySize = 4 << 20
	maxConcurrentUsageExports = 2
)

func normalizeUpstreamBaseURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if len(trimmed) >= 3 && strings.EqualFold(trimmed[len(trimmed)-3:], "/v1") {
		trimmed = trimmed[:len(trimmed)-3]
	}
	return strings.TrimRight(trimmed, "/")
}

// validateUpstreamBaseURL:供应商地址只允许绝对 https（本地测试可显式放行 http），
// 拒绝 userinfo/query/fragment，避免把解密后的上游密钥发往难以审计的目标。
func validateUpstreamBaseURL(raw string, allowInsecure bool) (string, error) {
	normalized := normalizeUpstreamBaseURL(raw)
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.Host == "" {
		return "", errors.New("baseUrl 不是合法的绝对地址")
	}
	if parsed.Scheme != "https" && !(allowInsecure && parsed.Scheme == "http") {
		return "", errors.New("baseUrl 必须使用 https")
	}
	if parsed.User != nil {
		return "", errors.New("baseUrl 不允许包含 userinfo")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("baseUrl 不允许包含查询串或片段")
	}
	return normalized, nil
}

func registerConsoleOpsRoutes(router *gin.Engine, deps *Deps) {
	group := router.Group("/console/api")

	// 探测与网关共用标准协议路径，由 upstreamurl.Join 适配供应商 API 版本前缀。
	probeRequest := func(protocol store.UpstreamProtocol, model string) (string, []byte) {
		switch protocol {
		case store.ProtocolOpenAIResponses:
			return "/v1/responses", mustJSONBytes(map[string]any{
				"model": model, "input": "ping", "max_output_tokens": 16,
			})
		case store.ProtocolAnthropicMessages:
			return "/v1/messages", mustJSONBytes(map[string]any{
				"model": model, "max_tokens": 1,
				"messages": []any{map[string]any{"role": "user", "content": "ping"}},
			})
		default:
			return "/v1/chat/completions", mustJSONBytes(map[string]any{
				"model": model, "messages": []any{map[string]any{"role": "user", "content": "ping"}},
				"max_tokens": 1, "stream": false,
			})
		}
	}

	decryptProviderKey := func(c *gin.Context, provider *store.UpstreamProviderRecord) (string, bool) {
		if media.IsTokonHappyWanProviderName(provider.Name) && !media.IsTokonHappyWanProviderConfig(provider.BaseURL, provider.Protocol) {
			c.JSON(400, fail(400, "Tokon HappyWan 专用渠道的地址或协议不合法"))
			return "", false
		}
		if provider.APIKeyCiphertext == "" {
			return "", true
		}
		if deps.SecretBox == nil {
			c.JSON(500, fail(500, "平台密钥未配置，无法解密该供应商的 API Key"))
			return "", false
		}
		apiKey, err := deps.SecretBox.Decrypt(provider.APIKeyCiphertext)
		if err != nil {
			c.JSON(500, fail(500, "供应商 API Key 解密失败（PLATFORM_SECRET_KEY 是否更换过？）"))
			return "", false
		}
		return apiKey, true
	}

	// ---- providers ----

	group.GET("/providers", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		providers, err := deps.Store.ListUpstreamProviders(c.Request.Context(), true)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		rows := make([]providerPublic, 0, len(providers))
		for i := range providers {
			rows = append(rows, toPublicProvider(&providers[i]))
		}
		c.JSON(200, okData(gin.H{"providers": rows}))
	})

	group.POST("/providers", func(c *gin.Context) {
		// 新建供应商会绑定/加密平台级密钥，仅 root 可操作。
		admin, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		name, okName := trimmedRequired(body["name"], 1, 80)
		baseURL, okBase := trimmedRequired(body["baseUrl"], 1, 300)
		if !okName || !okBase {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		normalizedBaseURL, baseURLErr := validateUpstreamBaseURL(baseURL, deps.Env.AllowInsecureUpstreamURLs)
		if baseURLErr != nil {
			c.JSON(400, fail(400, baseURLErr.Error()))
			return
		}
		protocol := store.ProtocolOpenAIChatCompletions
		if raw, exists := body["protocol"]; exists {
			parsed, okProtocol := parseProtocol(raw)
			if !okProtocol {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			protocol = parsed
		}
		if media.IsTokonHappyWanProviderName(name) && !media.IsTokonHappyWanProviderConfig(normalizedBaseURL, protocol) {
			c.JSON(400, fail(400, "Tokon HappyWan 专用渠道需要使用 Tokon 地址和 OpenAI Chat Completions 协议"))
			return
		}
		apiKey, hasKey, hasKeyField, okKey := parseNullableTrimmedString(body["apiKey"], 400)
		if !okKey || (hasKeyField && body["apiKey"] != nil && !hasKey) {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		ciphertext, hint := "", ""
		if hasKeyField && body["apiKey"] != nil {
			if apiKey == "" {
				// 显式空串 = 清除(与 null 同义)。
			} else if deps.SecretBox == nil {
				c.JSON(400, fail(400, "未配置 PLATFORM_SECRET_KEY，无法安全存储上游密钥"))
				return
			} else {
				encrypted, err := deps.SecretBox.Encrypt(apiKey)
				if err != nil {
					internalError(c, deps, err)
					return
				}
				ciphertext, hint = encrypted, hintOf(apiKey)
			}
		}
		anthropicVersion, _, hasVersionField, okVersion := parseNullableTrimmedString(body["anthropicVersion"], 40)
		if !okVersion {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		timeoutMs, hasTimeout, okTimeout := parseNullableInt(body["timeoutMs"], 1000, 600_000)
		if !okTimeout {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		enabled := true
		if raw, exists := body["enabled"]; exists {
			parsed, okBool := boolValue(raw)
			if !okBool {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			enabled = parsed
		}
		input := store.CreateUpstreamProviderInput{
			Name: name, BaseURL: normalizedBaseURL, Protocol: protocol,
			APIKeyCiphertext: ciphertext, APIKeyHint: hint, Enabled: &enabled,
		}
		if hasVersionField && anthropicVersion != "" {
			input.AnthropicVersion = &anthropicVersion
		}
		_ = hasKey
		if hasTimeout && timeoutMs > 0 {
			input.TimeoutMs = &timeoutMs
		}
		provider, err := deps.Store.CreateUpstreamProvider(ctx, input)
		if err != nil {
			c.JSON(409, fail(409, err.Error()))
			return
		}
		writeAudit(ctx, deps, admin, "provider.create", "provider", provider.ID, map[string]any{
			"name": provider.Name, "protocol": string(provider.Protocol),
		})
		deps.ConfigEvents.Emit(events.DomainProviders)
		c.JSON(200, okData(gin.H{"provider": toPublicProvider(provider)}))
	})

	group.PATCH("/providers/:id", func(c *gin.Context) {
		admin, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		// 改上游地址或替换密钥可能把平台密钥送往新目标，仅 root 可操作。
		_, hasBaseURL := body["baseUrl"]
		_, hasAPIKey := body["apiKey"]
		if (hasBaseURL || hasAPIKey) && admin.Role != store.RoleRoot {
			c.JSON(403, fail(403, "无权访问此功能"))
			return
		}
		var patch store.UpdateUpstreamProviderPatch
		if raw, exists := body["name"]; exists {
			name, okName := trimmedRequired(raw, 1, 80)
			if !okName {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			patch.Name = &name
		}
		if raw, exists := body["baseUrl"]; exists {
			baseURL, okBase := trimmedRequired(raw, 1, 300)
			if !okBase {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			normalized, baseURLErr := validateUpstreamBaseURL(baseURL, deps.Env.AllowInsecureUpstreamURLs)
			if baseURLErr != nil {
				c.JSON(400, fail(400, baseURLErr.Error()))
				return
			}
			patch.BaseURL = &normalized
		}
		if raw, exists := body["protocol"]; exists {
			parsed, okProtocol := parseProtocol(raw)
			if !okProtocol {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			patch.Protocol = &parsed
		}
		if _, hasKeyField := body["apiKey"]; hasKeyField {
			apiKey, hasKey, _, okKey := parseNullableTrimmedString(body["apiKey"], 400)
			if !okKey {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			patch.ProvideAPIKey = true
			if hasKey && apiKey != "" {
				if deps.SecretBox == nil {
					c.JSON(400, fail(400, "未配置 PLATFORM_SECRET_KEY，无法安全存储上游密钥"))
					return
				}
				encrypted, err := deps.SecretBox.Encrypt(apiKey)
				if err != nil {
					internalError(c, deps, err)
					return
				}
				patch.APIKeyCiphertext, patch.APIKeyHint = encrypted, hintOf(apiKey)
			}
		}
		if _, hasVersionField := body["anthropicVersion"]; hasVersionField {
			version, hasVersion, _, okVersion := parseNullableTrimmedString(body["anthropicVersion"], 40)
			if !okVersion {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			patch.ProvideAnthropicVersion = true
			if hasVersion && version != "" {
				patch.AnthropicVersion = &version
			}
		}
		if _, hasTimeoutField := body["timeoutMs"]; hasTimeoutField {
			timeout, hasTimeout, okTimeout := parseNullableInt(body["timeoutMs"], 1000, 600_000)
			if !okTimeout {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			patch.ProvideTimeoutMs = true
			if hasTimeout && timeout > 0 {
				patch.TimeoutMs = &timeout
			}
		}
		if raw, exists := body["enabled"]; exists {
			parsed, okBool := boolValue(raw)
			if !okBool {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			patch.Enabled = &parsed
		}
		checkingProtocol := patch.Protocol != nil || patch.Enabled != nil && *patch.Enabled
		if checkingProtocol || patch.Name != nil || patch.BaseURL != nil || patch.ProvideAPIKey {
			current, err := deps.Store.GetUpstreamProvider(ctx, c.Param("id"))
			if err != nil {
				internalError(c, deps, err)
				return
			}
			if current == nil {
				c.JSON(404, fail(404, "供应商不存在"))
				return
			}
			protocol := current.Protocol
			if patch.Protocol != nil {
				protocol = *patch.Protocol
			}
			reserved := media.IsTokonHappyWanProviderName(current.Name)
			if patch.Name != nil && *patch.Name != current.Name && (reserved || media.IsTokonHappyWanProviderName(*patch.Name)) {
				c.JSON(400, fail(400, "请保留 Tokon HappyWan 专用渠道的分组名称"))
				return
			}
			baseURL := current.BaseURL
			if patch.BaseURL != nil {
				baseURL = *patch.BaseURL
			}
			if reserved && !media.IsTokonHappyWanProviderConfig(baseURL, protocol) {
				c.JSON(400, fail(400, "Tokon HappyWan 专用渠道需要使用 Tokon 地址和 OpenAI Chat Completions 协议"))
				return
			}
			if checkingProtocol {
				if err := validateProviderRouteProtocolMutation(ctx, deps, current.ID, protocol); err != nil {
					if writeRouteProtocolConflict(c, err) {
						return
					}
					internalError(c, deps, err)
					return
				}
			}
		}
		provider, err := deps.Store.UpdateUpstreamProvider(ctx, c.Param("id"), patch)
		if err != nil {
			if writeRouteProtocolConflict(c, err) {
				return
			}
			internalError(c, deps, err)
			return
		}
		if provider == nil {
			c.JSON(404, fail(404, "供应商不存在"))
			return
		}
		auditFields := make([]string, 0, len(body))
		for key := range body {
			auditFields = append(auditFields, key)
		}
		sort.Strings(auditFields)
		writeAudit(ctx, deps, admin, "provider.update", "provider", provider.ID, map[string]any{"fields": auditFields})
		deps.ConfigEvents.Emit(events.DomainProviders)
		c.JSON(200, okData(gin.H{"provider": toPublicProvider(provider)}))
	})

	group.DELETE("/providers/:id", func(c *gin.Context) {
		admin, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		existing, err := deps.Store.GetUpstreamProvider(ctx, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		removed, err := deps.Store.DeleteUpstreamProvider(ctx, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if !removed {
			c.JSON(404, fail(404, "供应商不存在"))
			return
		}
		name := any(nil)
		if existing != nil {
			name = existing.Name
		}
		writeAudit(ctx, deps, admin, "provider.delete", "provider", c.Param("id"), map[string]any{"name": name})
		deps.ConfigEvents.Emit(events.DomainProviders)
		c.JSON(200, gin.H{"code": 0})
	})

	group.GET("/providers/:id/models", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		modelTypes := c.QueryArray("type")
		modelType := c.Query("type")
		if len(modelTypes) > 0 {
			switch modelType {
			case "text", "image", "video", "audio", "all":
			default:
				c.JSON(400, fail(400, "模型类型不合法"))
				return
			}
			if len(modelTypes) != 1 {
				c.JSON(400, fail(400, "模型类型不合法"))
				return
			}
		}
		adapter := c.Query("adapter")
		if adapters := c.QueryArray("adapter"); len(adapters) > 0 && (len(adapters) != 1 || adapter != "toapis") {
			c.JSON(400, fail(400, "媒体适配器不合法"))
			return
		}
		ctx := c.Request.Context()
		provider, err := deps.Store.GetUpstreamProvider(ctx, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if provider == nil {
			c.JSON(404, fail(404, "供应商不存在"))
			return
		}
		apiKey, okKey := decryptProviderKey(c, provider)
		if !okKey {
			return
		}
		headers := map[string]string{}
		// 媒体认证由显式 adapter 决定；供应商的文字协议不能把 ToAPIs 的 Bearer 改为 x-api-key。
		if provider.Protocol == store.ProtocolAnthropicMessages && adapter != "toapis" {
			if apiKey != "" {
				headers["x-api-key"] = apiKey
			}
			version := provider.AnthropicVersion
			if version == "" {
				version = anthropicVersionFallback
			}
			headers["anthropic-version"] = version
		} else if apiKey != "" {
			headers["authorization"] = "Bearer " + apiKey
		}
		urls := []string{upstreamurl.Join(provider.BaseURL, "/v1/models")}
		// 保留媒体页对无版本前缀的显式支持；版本化前缀已由共用规则处理，不能重复探测。
		if c.Query("base") == "prefix" && adapter != "toapis" {
			directURL := upstreamurl.Join(provider.BaseURL, "/models")
			if directURL != urls[0] {
				urls = append([]string{directURL}, urls...)
			}
		}
		var (
			bodyBytes  []byte
			lastStatus int
			lastDetail string
			networkErr error
		)
		for _, upstreamURL := range urls {
			// ToAPIs 默认仅返回文字模型；媒体发现显式带类型，不能把空视频目录当作账号未授权。
			if modelType != "" {
				upstreamURL += "?" + url.Values{"type": []string{modelType}}.Encode()
			}
			requestCtx, cancel := context.WithTimeout(ctx, upstreamModelListTimeout*time.Millisecond)
			req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, upstreamURL, nil)
			if err != nil {
				cancel()
				internalError(c, deps, err)
				return
			}
			for key, value := range headers {
				req.Header.Set(key, value)
			}
			resp, err := deps.HTTPClient.Do(req)
			if err != nil {
				cancel()
				networkErr = err
				break
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				bodyBytes, err = io.ReadAll(io.LimitReader(resp.Body, maxProviderModelsBodySize+1))
				resp.Body.Close()
				cancel()
				if err != nil || len(bodyBytes) > maxProviderModelsBodySize {
					c.JSON(502, fail(502, "上游模型列表响应过大或读取失败"))
					return
				}
				break
			}
			detailBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			resp.Body.Close()
			cancel()
			lastStatus = resp.StatusCode
			lastDetail = redactSecretString(string(detailBytes), apiKey)
			// 只有路径不存在时才换下一个候选；鉴权失败/限流等重试无意义。
			if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
				break
			}
		}
		if networkErr != nil {
			deps.Logger.Warn("获取上游模型列表失败", "providerId", provider.ID, "error", networkErr)
			c.JSON(504, fail(504, "上游不可达或响应超时"))
			return
		}
		if bodyBytes == nil {
			message := "上游返回 HTTP " + strconv.Itoa(lastStatus)
			if lastDetail != "" {
				message += ": " + lastDetail
			}
			c.JSON(502, fail(502, message))
			return
		}
		var payload any
		_ = json.Unmarshal(bodyBytes, &payload)
		rows := []any{}
		switch typed := payload.(type) {
		case []any:
			rows = typed
		case map[string]any:
			if data, ok := typed["data"].([]any); ok {
				rows = data
			}
		}
		models := make([]string, 0, len(rows))
		for _, row := range rows {
			record, ok := row.(map[string]any)
			if !ok {
				continue
			}
			id, exists := record["id"]
			if !exists || id == nil {
				continue
			}
			if idStr, ok := id.(string); ok && idStr != "" {
				models = append(models, idStr)
			}
		}
		sort.Strings(models)
		c.JSON(200, okData(gin.H{"models": models}))
	})

	group.POST("/providers/:id/test", func(c *gin.Context) {
		admin, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		provider, err := deps.Store.GetUpstreamProvider(ctx, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if provider == nil {
			c.JSON(404, fail(404, "供应商不存在"))
			return
		}
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		probeModel := ""
		if raw, exists := body["model"]; exists {
			parsed, okModel := trimmedRequired(raw, 1, 200)
			if !okModel {
				c.JSON(400, fail(400, "请求参数不合法"))
				return
			}
			probeModel = parsed
		}
		if probeModel != "" && media.IsTokonHappyWanProviderName(provider.Name) {
			c.JSON(400, fail(400, "Tokon HappyWan 专用渠道使用模型目录验证连接"))
			return
		}
		apiKey, okKey := decryptProviderKey(c, provider)
		if !okKey {
			return
		}
		headers := map[string]string{"content-type": "application/json"}
		if provider.Protocol == store.ProtocolAnthropicMessages {
			if apiKey != "" {
				headers["x-api-key"] = apiKey
			}
			version := provider.AnthropicVersion
			if version == "" {
				version = anthropicVersionFallback
			}
			headers["anthropic-version"] = version
		} else if apiKey != "" {
			headers["authorization"] = "Bearer " + apiKey
		}
		url := upstreamurl.Join(provider.BaseURL, "/v1/models")
		var bodyBytes []byte
		method := http.MethodGet
		if probeModel != "" {
			path, payload := probeRequest(provider.Protocol, probeModel)
			url = upstreamurl.Join(provider.BaseURL, path)
			bodyBytes = payload
			method = http.MethodPost
		}
		testTimeout := int64(providerTestTimeoutMs)
		if provider.TimeoutMs > 0 && provider.TimeoutMs < testTimeout {
			testTimeout = provider.TimeoutMs
		}
		startedAt := deps.Now()
		requestCtx, cancel := context.WithTimeout(ctx, time.Duration(testTimeout)*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(requestCtx, method, url, strings.NewReader(string(bodyBytes)))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		persist := func(outcome store.ProviderTestOutcome) {
			if err := deps.Store.RecordProviderTestResult(ctx, provider.ID, outcome); err != nil {
				deps.Logger.Warn("供应商测试结果落库失败", "providerId", provider.ID, "error", err)
			}
			writeAudit(ctx, deps, admin, "provider.test", "provider", provider.ID, map[string]any{
				"ok": outcome.OK, "kind": outcome.Kind,
			})
		}
		resp, err := deps.HTTPClient.Do(req)
		latencyMs := deps.Now().Sub(startedAt).Milliseconds()
		if err != nil {
			// blocked = 出站边界拒绝了该目标（私网/回环/云元数据/NAT64 内嵌私网）。
			// 这类失败重试不会好转，运维要改的是 baseUrl，所以必须与真实网络故障区分开。
			kind := "network"
			switch {
			case errors.Is(err, netguard.ErrBlockedTarget):
				kind = "blocked"
			case requestCtx.Err() == context.DeadlineExceeded:
				kind = "timeout"
			}
			outcome := store.ProviderTestOutcome{OK: false, Kind: kind, LatencyMs: latencyMs, Model: probeModel}
			deps.Logger.Warn("供应商测试失败", "providerId", provider.ID, "withModel", probeModel != "", "kind", kind)
			persist(outcome)
			c.JSON(200, okData(gin.H{
				"ok": false, "kind": kind, "status": nil, "latencyMs": latencyMs, "detail": nil,
			}))
			return
		}
		defer func() {
			// 2xx 探测路径不消费响应体，排空有限尾部再关闭以复用上游 Keep-Alive 连接。
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			detailBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			detail := redactSecretString(string(detailBytes), apiKey)
			kind := "upstream_error"
			switch {
			case resp.StatusCode == 401 || resp.StatusCode == 403:
				kind = "auth"
			case resp.StatusCode == 404:
				kind = "not_found"
			case resp.StatusCode == 429:
				kind = "rate_limited"
			}
			status := int64(resp.StatusCode)
			outcome := store.ProviderTestOutcome{
				OK: false, Kind: kind, Status: &status, LatencyMs: latencyMs,
				Model: probeModel, Detail: detail,
			}
			persist(outcome)
			c.JSON(200, okData(gin.H{
				"ok": false, "kind": kind, "status": resp.StatusCode, "latencyMs": latencyMs, "detail": detail,
			}))
			return
		}
		status := int64(resp.StatusCode)
		outcome := store.ProviderTestOutcome{
			OK: true, Kind: "ok", Status: &status, LatencyMs: latencyMs, Model: probeModel,
		}
		persist(outcome)
		c.JSON(200, okData(gin.H{
			"ok": true, "kind": "ok", "status": resp.StatusCode, "latencyMs": latencyMs, "detail": nil,
		}))
	})

	// ---- model pricing ----

	group.GET("/model-pricing", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		doc, err := loadPricingDoc(c.Request.Context(), deps.Store)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		c.JSON(200, okData(doc))
	})

	group.PUT("/model-pricing", func(c *gin.Context) {
		admin, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法（条目需含模型 ID、显示名与非负价格，并携带 expectedVersion）"))
			return
		}
		expectedVersion, okVersion := trimmedRequired(body["expectedVersion"], 1, 64)
		rawEntries, okEntries := body["entries"].([]any)
		if !okVersion || !okEntries || len(rawEntries) < 1 || len(rawEntries) > 2000 {
			c.JSON(400, fail(400, "请求参数不合法（条目需含模型 ID、显示名与非负价格，并携带 expectedVersion）"))
			return
		}
		byID := map[string]pricing.PricingEntry{}
		order := []string{}
		for _, raw := range rawEntries {
			record, okRecord := raw.(map[string]any)
			if !okRecord {
				c.JSON(400, fail(400, "请求参数不合法（条目需含模型 ID、显示名与非负价格，并携带 expectedVersion）"))
				return
			}
			modelID, okModel := trimmedRequired(record["modelId"], 1, 120)
			displayName, okName := trimmedRequired(record["displayName"], 1, 120)
			input, okInput := parsePriceString(record["inputCostPerMillion"])
			output, okOutput := parsePriceString(record["outputCostPerMillion"])
			if !okModel || !okName || !okInput || !okOutput {
				c.JSON(400, fail(400, "请求参数不合法（条目需含模型 ID、显示名与非负价格，并携带 expectedVersion）"))
				return
			}
			cacheRead := "0.000000"
			if rawPrice, exists := record["cacheReadCostPerMillion"]; exists {
				parsed, okPrice := parsePriceString(rawPrice)
				if !okPrice {
					c.JSON(400, fail(400, "请求参数不合法（条目需含模型 ID、显示名与非负价格，并携带 expectedVersion）"))
					return
				}
				cacheRead = parsed
			}
			cacheCreation := "0.000000"
			if rawPrice, exists := record["cacheCreationCostPerMillion"]; exists {
				parsed, okPrice := parsePriceString(rawPrice)
				if !okPrice {
					c.JSON(400, fail(400, "请求参数不合法（条目需含模型 ID、显示名与非负价格，并携带 expectedVersion）"))
					return
				}
				cacheCreation = parsed
			}
			offPeak := ""
			if rawMultiplier, exists := record["offPeakMultiplier"]; exists && rawMultiplier != nil && rawMultiplier != "" {
				parsed, okPrice := parsePriceString(rawMultiplier)
				if !okPrice {
					c.JSON(400, fail(400, "offPeakMultiplier 必须是非负数"))
					return
				}
				multiplier, err := strconv.ParseFloat(parsed, 64)
				if err != nil || multiplier > 10 {
					c.JSON(400, fail(400, "offPeakMultiplier 不能超过 10"))
					return
				}
				offPeak = parsed
			}
			currency, _ := trimmedOptional(record["currency"], 8)
			if _, exists := byID[modelID]; !exists {
				order = append(order, modelID)
			}
			byID[modelID] = pricing.PricingEntry{
				ModelID: modelID, DisplayName: displayName,
				InputCostPerMillion: input, OutputCostPerMillion: output,
				CacheReadCostPerMillion: cacheRead, CacheCreationCostPerMillion: cacheCreation,
				OffPeakMultiplier: offPeak, Currency: currency,
			}
		}
		entries := make([]pricing.PricingEntry, 0, len(order))
		for _, modelID := range order {
			entries = append(entries, byID[modelID])
		}
		// 前端新增条目是追加到数组末尾，若原样落库会永远沉底；
		// 定价文档无自定义排序语义，统一按模型 ID 首字母排序后保存并返回。
		pricing.SortEntries(entries)
		saved, err := deps.Store.SaveModelPricing(ctx, entries, expectedVersion)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if saved == nil {
			c.JSON(409, fail(409, "定价库已被他人修改，请刷新页面后重试"))
			return
		}
		// 通知网关与控制面失效模型成本定价缓存。
		if deps.ConfigEvents != nil {
			deps.ConfigEvents.Emit(events.DomainPlatformConfig)
		}
		writeAudit(ctx, deps, admin, "pricing.update", "", "", map[string]any{"entries": len(entries)})
		c.JSON(200, okData(saved))
	})

	// ---- config ----

	group.GET("/config", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		ctx := c.Request.Context()
		values, err := deps.Store.GetConfigValues(ctx, []string{
			contracts.PlatformConfigKeyHelp,
			contracts.PlatformConfigKeyForceUpdate,
		})
		if err != nil {
			internalError(c, deps, err)
			return
		}
		help, _ := jsonDecode(values[contracts.PlatformConfigKeyHelp])
		force, _ := jsonDecode(values[contracts.PlatformConfigKeyForceUpdate])
		c.JSON(200, okData(gin.H{
			"help": help, "forceUpdate": force,
			"releaseManifestEnabled": deps.Env.ReleaseManifestEnabled,
		}))
	})

	group.PUT("/config", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		ctx := c.Request.Context()
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		// 更新清单仍是固定 0.0.0 stub；此时启用强制更新会让客户端要求升级却拉不到包。
		if raw, exists := body["forceUpdate"]; exists && !deps.Env.ReleaseManifestEnabled {
			if obj, isObject := raw.(map[string]any); isObject {
				if value, isString := obj["minimalVersion"].(string); isString && strings.TrimSpace(value) != "" {
					c.JSON(400, fail(400, "桌面更新清单尚未接入安装包分发，不能启用强制更新"))
					return
				}
			}
		}
		for _, field := range []string{"help", "forceUpdate"} {
			if raw, exists := body[field]; exists {
				encoded, err := jsonMarshalNoHTML(raw)
				if err != nil {
					internalError(c, deps, err)
					return
				}
				key := contracts.PlatformConfigKeyHelp
				if field == "forceUpdate" {
					key = contracts.PlatformConfigKeyForceUpdate
				}
				if err := deps.Store.SetConfigValue(ctx, key, encoded); err != nil {
					internalError(c, deps, err)
					return
				}
			}
		}
		deps.ConfigEvents.Emit(events.DomainPlatformConfig)
		c.JSON(200, gin.H{"code": 0})
	})

	// ---- usage ----

	parseUsageQueryFilter := func(c *gin.Context) (store.UsageFilter, bool) {
		filter := store.UsageFilter{}
		if value := c.Query("teamId"); value != "" {
			filter.TeamID = value
		}
		if value := c.Query("userId"); value != "" {
			if !uuidShape(value) {
				c.JSON(400, fail(400, "userId 不合法"))
				return filter, false
			}
			filter.UserID = value
		}
		if value := c.Query("model"); value != "" {
			filter.Model = value
		}
		if value := c.Query("from"); value != "" {
			if parsed, ok := parseQueryTime(value); ok {
				filter.From = &parsed
			} else {
				c.JSON(400, fail(400, "开始时间不合法"))
				return filter, false
			}
		}
		if value := c.Query("to"); value != "" {
			if parsed, ok := parseQueryTime(value); ok {
				filter.To = &parsed
			} else {
				c.JSON(400, fail(400, "结束时间不合法"))
				return filter, false
			}
		}
		if filter.From != nil && filter.To != nil && filter.To.Before(*filter.From) {
			c.JSON(400, fail(400, "开始时间不能晚于结束时间"))
			return filter, false
		}
		statusRaw := c.Query("status")
		if statusRaw != "" {
			if statusRaw != "ok" && statusRaw != "error" && statusRaw != "aborted" {
				c.JSON(400, fail(400, "status 只支持 ok / error / aborted"))
				return filter, false
			}
			filter.Status = store.UsageStatus(statusRaw)
		}
		providerRaw := c.Query("providerId")
		if providerRaw != "" {
			if !uuidShape(providerRaw) {
				c.JSON(400, fail(400, "providerId 不合法"))
				return filter, false
			}
			filter.ProviderID = providerRaw
		}
		if requestID := strings.TrimSpace(c.Query("requestId")); requestID != "" {
			if len(requestID) > 200 {
				c.JSON(400, fail(400, "requestId 过长"))
				return filter, false
			}
			filter.RequestID = requestID
		}
		if !scopeUsageFilter(c, deps, &filter) {
			return filter, false
		}
		if !resolveUsageModelFilter(c, deps, &filter) {
			return filter, false
		}
		return filter, true
	}

	// 旧入口组合返回两部分。拆分入口共享范围、展示投影与游标规则，翻页不再重复读取全期汇总。
	usage := func(summary, detail bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			user, ok := requireConsoleUser(c.Request.Context(), deps, c)
			if !ok {
				return
			}
			filter, valid := parseUsageQueryFilter(c)
			if !valid || !prepareModelDisplay(c, deps) {
				return
			}
			ctx := c.Request.Context()
			result := gin.H{}
			if summary {
				optionsFilter := filter
				optionsFilter.Model, optionsFilter.Models = "", nil
				rows, err := deps.Store.AggregateUsage(ctx, optionsFilter)
				if err != nil {
					internalError(c, deps, err)
					return
				}
				options := aggregateUsageForConsole(c, rows)
				modelOptions := make([]gin.H, 0, len(options))
				aggregates := options
				// 一次拿到的模型选项已经是授权范围内各模型的汇总，可直接按公开键选取。
				selected := c.Query("model")
				if selected != "" {
					aggregates = []aggregatePublic{}
				}
				for _, row := range options {
					modelOptions = append(modelOptions, gin.H{"modelId": row.Model, "displayName": row.ModelDisplayName, "enabled": true})
					if selected == row.Model {
						aggregates = append(aggregates, row)
					}
				}
				var costSummary *store.UsageCostSummary
				if user.Role == store.RoleRoot {
					costSummary, err = deps.Store.AggregateUsageCosts(ctx, filter)
					if err != nil {
						internalError(c, deps, err)
						return
					}
				}
				result["aggregates"], result["modelOptions"], result["costSummary"] = aggregates, modelOptions, toPublicUsageCostSummary(costSummary)
			}
			if detail {
				limit := int64(100)
				if rawLimit, okParse := parseLeadingInt(c.Query("limit")); okParse && rawLimit > 0 {
					if rawLimit > 500 {
						rawLimit = 500
					}
					limit = rawLimit
				}
				cursorRaw := c.Query("cursor")
				cursorCreatedAt, cursorID, cursorOK := decodeUsageCursor(cursorRaw)
				if cursorRaw != "" && !cursorOK {
					c.JSON(400, fail(400, "分页游标不合法"))
					return
				}
				if cursorOK {
					parsed, okTime := parseQueryTime(cursorCreatedAt)
					if !okTime {
						c.JSON(400, fail(400, "分页游标不合法"))
						return
					}
					filter.CursorCreatedAt = &parsed
					filter.CursorID = cursorID
				}
				pageLimit := limit + 1
				filter.Limit = &pageLimit
				// 非 root 用量视图不展示价格/成本快照，直接跳过 price_snapshot JSONB 读取与反序列化。
				if user.Role != store.RoleRoot {
					filter.OmitPriceSnapshot = true
				}
				records, err := deps.Store.ListUsage(c.Request.Context(), filter)
				if err != nil {
					internalError(c, deps, err)
					return
				}
				hasMore := int64(len(records)) > limit
				if hasMore {
					records = records[:limit]
				}
				var nextCursor *string
				if hasMore && len(records) > 0 {
					last := records[len(records)-1]
					cursor := encodeUsageCursor(last.CreatedAt, last.ID)
					nextCursor = &cursor
				}
				rows := make([]any, 0, len(records))
				for i := range records {
					rows = append(rows, usageForConsole(c, &records[i]))
				}

				result["records"], result["nextCursor"] = rows, nextCursor
			}
			c.JSON(200, okData(result))
		}
	}
	group.GET("/usage", usage(true, true))
	group.GET("/usage/summary", usage(true, false))
	group.GET("/usage/records", usage(false, true))

	usageSeries := func(batch bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			user, ok := requireConsoleUser(c.Request.Context(), deps, c)
			if !ok {
				return
			}
			ctx := c.Request.Context()
			var dimension store.UsageSeriesGroupDimension
			if batch {
				dimension = store.UsageSeriesGroupDimension(c.Query("groupBy"))
				switch dimension {
				case store.UsageSeriesGroupTeam:
					if _, ok := requireRoot(ctx, deps, c); !ok {
						return
					}
				case store.UsageSeriesGroupUser, store.UsageSeriesGroupModel:
				default:
					c.JSON(400, fail(400, "趋势分组只支持 model / team / user"))
					return
				}
			}
			filter, valid := parseUsageQueryFilter(c)
			if !valid {
				return
			}
			if batch && (filter.From == nil || filter.To == nil) {
				c.JSON(400, fail(400, "批量趋势必须限定时间范围"))
				return
			}
			granularity := store.SeriesGranularityDay
			switch c.Query("granularity") {
			case "", "day":
			case "hour":
				granularity = store.SeriesGranularityHour
			case "total":
				if dimension != store.UsageSeriesGroupUser {
					c.JSON(400, fail(400, "仅成员排行支持区间合计"))
					return
				}
				granularity = store.SeriesGranularityTotal
			default:
				c.JSON(400, fail(400, "趋势粒度不合法"))
				return
			}
			if filter.From != nil && filter.To != nil {
				span := filter.To.Sub(*filter.From)
				if granularity == store.SeriesGranularityHour && span > 31*24*time.Hour {
					c.JSON(400, fail(400, "小时粒度最多查询 31 天范围"))
					return
				}
				if span > 3660*24*time.Hour {
					c.JSON(400, fail(400, "趋势最多查询 3660 天范围"))
					return
				}
			}
			if !batch {
				series, err := deps.Store.AggregateUsageSeries(ctx, filter, granularity)
				if err != nil {
					internalError(c, deps, err)
					return
				}
				rows := make([]seriesPublic, 0, len(series))
				for _, row := range series {
					rows = append(rows, toPublicSeries(row))
				}
				c.JSON(200, okData(gin.H{"series": rows}))
				return
			}
			groupIDs := c.QueryArray("groupId")
			if len(groupIDs) > 1000 {
				c.JSON(400, fail(400, "趋势分组最多 1000 项"))
				return
			}
			for _, id := range groupIDs {
				if id == "" || len(id) > 200 {
					c.JSON(400, fail(400, "趋势分组 ID 不合法"))
					return
				}
				if (dimension == store.UsageSeriesGroupTeam || dimension == store.UsageSeriesGroupUser) && !uuidShape(id) {
					c.JSON(400, fail(400, "趋势分组 ID 不合法"))
					return
				}
			}
			if dimension == store.UsageSeriesGroupUser && filter.TeamID == "" {
				c.JSON(400, fail(400, "成员趋势必须限定团队"))
				return
			}

			// 租户的模型筛选键可能对应多个内部型号，在授权范围内聚合后按公开键合并、筛选。
			var visibleIDs map[string]bool
			if dimension == store.UsageSeriesGroupModel {
				if !prepareModelDisplay(c, deps) {
					return
				}
				if user.Role != store.RoleRoot && len(groupIDs) > 0 {
					visibleIDs = make(map[string]bool, len(groupIDs))
					for _, id := range groupIDs {
						visibleIDs[id] = true
					}
					groupIDs = nil
				}
			}
			rows, err := deps.Store.AggregateUsageSeriesByGroup(ctx, filter, granularity, dimension, groupIDs)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			c.JSON(200, okData(gin.H{"series": groupedSeriesForConsole(c, rows, dimension, visibleIDs)}))
		}
	}
	group.GET("/usage/series", usageSeries(false))
	group.GET("/usage/series/batch", usageSeries(true))

	// 限制同一实例内驻留的导出批次，直到响应写完或中止才归还槽位。
	exportSlots := make(chan struct{}, maxConcurrentUsageExports)
	group.GET("/usage/export", func(c *gin.Context) {
		user, ok := requireConsoleUser(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		filter, okFilter := parseUsageQueryFilter(c)
		if !okFilter {
			return
		}
		select {
		case exportSlots <- struct{}{}:
			defer func() { <-exportSlots }()
		default:
			c.Header("Retry-After", "5")
			c.JSON(http.StatusTooManyRequests, fail(http.StatusTooManyRequests, "当前导出任务较多，请稍后重试"))
			return
		}
		if !prepareModelDisplay(c, deps) {
			return
		}
		// 大导出需要跨批保持只读快照；限制总时长与每批写入时间，避免慢下载长期占用连接。
		ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Minute)
		defer cancel()
		controller := http.NewResponseController(c.Writer)
		defer controller.SetWriteDeadline(time.Time{})
		isRoot := user.Role == store.RoleRoot
		filename := "usage-" + deps.Now().UTC().Format("20060102-150405") + ".csv"
		header := []string{"时间(UTC)", "request_id", "用户ID", "团队ID", "设备ID", "模型", "思考强度", "思考预算Token", "输入Token", "输出Token", "缓存读", "缓存写", "费用microCR", "状态", "错误类型", "延迟ms"}
		if isRoot {
			header = append(header, "上游模型", "供应商ID", "客户端IP")
		}
		var writer *csv.Writer
		var expected int64
		var truncated bool
		writeBatch := func(batch store.UsageCSVBatch) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
			if writer == nil {
				// 首次写入就会提交 HTTP 响应头，浏览器无法从 Trailer 补读总数及截断标记。
				expected, truncated = batch.Count, batch.Truncated
				c.Header("content-type", "text/csv; charset=utf-8")
				c.Header("content-disposition", `attachment; filename="`+filename+`"`)
				c.Header("cache-control", "no-store")
				c.Header("x-usage-export-limit", strconv.Itoa(store.MaxUsageExportRows))
				c.Header("x-usage-export-count", strconv.FormatInt(expected, 10))
				if truncated {
					c.Header("x-usage-export-truncated", "1")
				}
				if _, err := c.Writer.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
					return err
				}
				writer = csv.NewWriter(c.Writer)
				if err := writer.Write(header); err != nil {
					return err
				}
			}
			for i := range batch.Rows {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				record := &batch.Rows[i]
				latency := ""
				if record.LatencyMs != nil {
					latency = strconv.FormatInt(*record.LatencyMs, 10)
				}
				budget := ""
				if record.ReasoningBudgetTokens != nil {
					budget = strconv.FormatInt(*record.ReasoningBudgetTokens, 10)
				}
				visibleUser, visibleDevice := consoleAccountID(c, record.UserID), record.DeviceTokenID
				if visibleUser != record.UserID {
					visibleDevice = ""
				}
				row := []string{isoString(record.CreatedAt), record.RequestID, visibleUser, record.TeamID, visibleDevice, exportUsageModel(c, record.Model), record.ReasoningEffort, budget,
					strconv.FormatInt(record.InputTokens, 10), strconv.FormatInt(record.OutputTokens, 10), strconv.FormatInt(record.CacheReadTokens, 10), strconv.FormatInt(record.CacheCreationTokens, 10),
					strconv.FormatInt(record.CreditsMicro, 10), string(record.Status), record.ErrorType, latency}
				if isRoot {
					row = append(row, record.UpstreamModel, record.ProviderID, record.ClientIP)
				}
				// CSV字段可能包含用户提供的request ID/模型名，防止表格软件把它解释为公式。
				for j, cell := range row {
					if strings.HasPrefix(cell, "=") || strings.HasPrefix(cell, "+") || strings.HasPrefix(cell, "-") || strings.HasPrefix(cell, "@") || strings.HasPrefix(cell, "\t") || strings.HasPrefix(cell, "\r") {
						row[j] = "'" + cell
					}
				}
				if err := writer.Write(row); err != nil {
					return err
				}
			}
			writer.Flush()
			if err := writer.Error(); err != nil {
				return err
			}
			return controller.Flush()
		}

		rowCount, err := deps.Store.StreamUsageCSV(ctx, filter, store.MaxUsageExportRows, isRoot, store.UsageExportStreamBatchSize, writeBatch)
		if err == nil && writer == nil {
			err = writeBatch(store.UsageCSVBatch{})
		}
		if err == nil && rowCount != expected {
			err = errors.New("用量导出实际条数与快照不一致")
		}
		if err != nil && !c.Writer.Written() {
			internalError(c, deps, err)
			return
		}
		// 导出是数据外流的主要形式：记录操作者、范围和条数，便于事后审计。
		exportDetail := map[string]any{
			"teamId": filter.TeamID, "userId": filter.UserID, "model": filter.Model,
			"providerId": filter.ProviderID, "count": rowCount, "truncated": truncated,
		}
		if err != nil {
			exportDetail["incomplete"] = true
		}
		if filter.TeamID != "" {
			writeTeamAudit(c.Request.Context(), deps, user, filter.TeamID, "usage.export", "usage", "", exportDetail)
		} else {
			writeAudit(c.Request.Context(), deps, user, "usage.export", "usage", "", exportDetail)
		}
		if err != nil {
			// 已经发送 200 后直接 return 会让客户端把半份 CSV 当成成功下载。
			// 由 net/http 中止传输，浏览器读取正文会失败，不能把错误 JSON 追加到 CSV。
			if c.Request.Context().Err() == nil {
				deps.Logger.Warn("用量 CSV 流式导出中途失败", "error", err, "exportedRows", rowCount)
			}
			panic(http.ErrAbortHandler)
		}
	})

	// ---- devices ----

	parseDeviceFilter := func(c *gin.Context, user *store.UserRecord) (store.DeviceTokenFilter, bool) {
		filter := store.DeviceTokenFilter{}
		if user.Role != store.RoleRoot {
			filter.UserID = user.ID
			return filter, true
		}
		if queryUser := c.Query("userId"); queryUser != "" {
			if !uuidShape(queryUser) {
				c.JSON(400, fail(400, "用户 ID 不合法"))
				return filter, false
			}
			filter.UserID = queryUser
			return filter, true
		}
		if teamID := c.Query("teamId"); teamID != "" {
			if !uuidShape(teamID) {
				c.JSON(400, fail(400, "团队 ID 不合法"))
				return filter, false
			}
			if _, ok := requireTeamAccess(c, deps, teamID, false); !ok {
				return filter, false
			}
			filter.TeamID = teamID
		}
		return filter, true
	}

	group.GET("/devices", func(c *gin.Context) {
		user, ok := requireConsoleUser(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		filter, valid := parseDeviceFilter(c, user)
		if !valid {
			return
		}
		if id := c.Query("id"); id != "" {
			if !uuidShape(id) {
				c.JSON(400, fail(400, "设备 ID 不合法"))
				return
			}
			filter.ID = id
		}
		limit := int64(500)
		if raw := c.Query("limit"); raw != "" {
			parsed, okParse := parseLeadingInt(raw)
			if !okParse || parsed < 1 {
				c.JSON(400, fail(400, "设备分页大小不合法"))
				return
			}
			limit = min(parsed, int64(500))
		}
		cursorRaw := c.Query("cursor")
		cursorCreatedAt, cursorID, cursorOK := decodeUsageCursor(cursorRaw)
		if cursorRaw != "" && !cursorOK {
			c.JSON(400, fail(400, "设备分页游标不合法"))
			return
		}
		if cursorOK {
			parsed, okTime := parseQueryTime(cursorCreatedAt)
			if !okTime {
				c.JSON(400, fail(400, "设备分页游标不合法"))
				return
			}
			filter.CursorCreatedAt = &parsed
			filter.CursorID = cursorID
		}
		filter.Limit = limit + 1
		tokens, err := deps.Store.ListDeviceTokensPage(c.Request.Context(), filter)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		hasMore := int64(len(tokens)) > limit
		if hasMore {
			tokens = tokens[:limit]
		}
		rows := make([]devicePublic, 0, len(tokens))
		for _, token := range tokens {
			email := token.UserEmail
			if email == "" {
				email = "(已删除)"
			}
			rows = append(rows, devicePublic{
				ID: token.ID, Name: token.Name, Platform: stringPtrOrNil(token.Platform),
				Hint: token.TokenHint, UserEmail: email, CreatedAt: isoString(token.CreatedAt),
				LastUsedAt: isoStringPtr(token.LastUsedAt), RevokedAt: isoStringPtr(token.RevokedAt),
			})
		}
		var nextCursor *string
		if hasMore && len(tokens) > 0 {
			last := tokens[len(tokens)-1]
			cursor := encodeUsageCursor(last.CreatedAt, last.ID)
			nextCursor = &cursor
		}
		c.JSON(200, okData(gin.H{"devices": rows, "nextCursor": nextCursor}))
	})

	group.GET("/devices/stats", func(c *gin.Context) {
		user, ok := requireConsoleUser(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		filter, valid := parseDeviceFilter(c, user)
		if !valid {
			return
		}
		now := deps.Now()
		summary, err := deps.Store.SummarizeDeviceTokens(c.Request.Context(), filter, now.Add(-24*time.Hour), shanghaiDailyStart(now, 14), user.Role == store.RoleRoot && c.Query("includeTeams") == "1", c.Query("includeDaily") == "1")
		if err != nil {
			internalError(c, deps, err)
			return
		}
		c.JSON(200, okData(summary))
	})

	group.POST("/devices/:id/revoke", func(c *gin.Context) {
		admin, ok := requireConsoleUser(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		if !uuidShape(c.Param("id")) {
			c.JSON(400, fail(400, "设备 ID 不合法"))
			return
		}
		ctx := c.Request.Context()
		device, err := deps.Store.FindDeviceTokenByID(ctx, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if device == nil {
			c.JSON(404, fail(404, "设备不存在"))
			return
		}
		if admin.Role != store.RoleRoot && device.UserID != admin.ID {
			c.JSON(403, fail(403, "只能吊销本人的设备凭据"))
			return
		}
		if err := deps.Store.RevokeDeviceToken(ctx, device.ID, deps.Now()); err != nil {
			internalError(c, deps, err)
			return
		}
		writeAudit(ctx, deps, admin, "device.revoke", "device", device.ID, nil)
		deps.ConfigEvents.Emit(events.DomainDevices)
		c.JSON(200, gin.H{"code": 0})
	})

	// ---- audit ----

	group.GET("/audit", func(c *gin.Context) {
		user, ok := requireConsoleUser(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		limit := int64(50)
		if rawLimit, okParse := parseLeadingInt(c.Query("limit")); okParse && rawLimit > 0 {
			if rawLimit > 500 {
				rawLimit = 500
			}
			limit = rawLimit
		}
		cursorRaw := c.Query("cursor")
		cursorCreatedAt, cursorID, cursorOK := decodeUsageCursor(cursorRaw)
		if cursorRaw != "" && !cursorOK {
			c.JSON(400, fail(400, "分页游标不合法"))
			return
		}
		pageLimit := limit + 1
		filter := store.AuditLogFilter{Limit: &pageLimit, TeamID: c.Query("teamId")}
		if user.Role != store.RoleRoot {
			membership, ok := selectedTeam(c, deps, true)
			if !ok {
				return
			}
			filter.TeamID = membership.Team.ID
		}
		if actor := c.Query("actorUserId"); actor != "" && user.Role == store.RoleRoot {
			filter.ActorUserID = actor
		}
		if cursorOK {
			parsed, okTime := parseQueryTime(cursorCreatedAt)
			if !okTime {
				c.JSON(400, fail(400, "分页游标不合法"))
				return
			}
			filter.CursorCreatedAt = &parsed
			filter.CursorID = cursorID
		}
		logs, err := deps.Store.ListAuditLogs(ctx, filter)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		hasMore := int64(len(logs)) > limit
		page := logs
		if hasMore {
			page = logs[:limit]
		}
		var nextCursor *string
		if hasMore && len(page) > 0 {
			last := page[len(page)-1]
			cursor := encodeUsageCursor(last.CreatedAt, last.ID)
			nextCursor = &cursor
		}
		rows := make([]auditPublic, 0, len(page))
		if user.Role != store.RoleRoot && (!prepareModelDisplay(c, deps) || !prepareAccountPrivacy(c, deps)) {
			return
		}
		for _, row := range page {
			rows = append(rows, auditForConsole(c, row))
		}
		c.JSON(200, okData(gin.H{"logs": rows, "nextCursor": nextCursor}))
	})
}

func mustJSONBytes(v any) []byte {
	raw, err := jsonMarshalNoHTML(v)
	if err != nil {
		return []byte(`{}`)
	}
	return raw
}

func hintOf(apiKey string) string {
	if len(apiKey) < 4 {
		return apiKey
	}
	return apiKey[len(apiKey)-4:]
}

// parseProtocol:protocol 白名单(三值)。
func parseProtocol(raw any) (store.UpstreamProtocol, bool) {
	value, ok := raw.(string)
	if !ok {
		return "", false
	}
	switch store.UpstreamProtocol(value) {
	case store.ProtocolOpenAIChatCompletions, store.ProtocolOpenAIResponses, store.ProtocolAnthropicMessages:
		return store.UpstreamProtocol(value), true
	default:
		return "", false
	}
}

// parseNullableTrimmedString:nullable optional 字符串(trim/max)。
// 返回 (值, 是否有非空值, 字段是否存在, 是否合法)。
func parseNullableTrimmedString(raw any, max int) (string, bool, bool, bool) {
	if raw == nil {
		return "", false, true, true
	}
	value, ok := raw.(string)
	if !ok {
		return "", false, true, false
	}
	trimmed := strings.TrimSpace(value)
	if len(trimmed) > max {
		return "", false, true, false
	}
	return trimmed, trimmed != "", true, true
}

// parseNullableInt:nullable optional 整数(min..max 仅在非空时校验)。
func parseNullableInt(raw any, min, max int64) (int64, bool, bool) {
	if raw == nil {
		return 0, false, true
	}
	numeric, ok := raw.(float64)
	if !ok || numeric != float64(int64(numeric)) {
		return 0, false, false
	}
	parsed := int64(numeric)
	if parsed < min || parsed > max {
		return 0, false, false
	}
	return parsed, true, true
}
