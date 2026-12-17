package apiapp

import (
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/credits"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func apiKeyBaseURL(configured string) string {
	parsed, err := url.Parse(configured)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery ||
		parsed.Fragment != "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	if parsed.Scheme == "http" {
		switch parsed.Hostname() {
		case "localhost", "127.0.0.1", "::1":
		default:
			return ""
		}
	}
	base := strings.TrimRight(parsed.String(), "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base
}

func apiKeyPublic(key store.APIKeyRecord, requests, usedMicro int64) gin.H {
	return gin.H{
		"limits": apiKeyLimitsPublic(key.APIKeyLimits),
		"id":     key.ID, "name": key.Name, "hint": crypto.PersonalAPIKeyPrefix + "…" + key.TokenHint,
		"createdAt": key.CreatedAt, "expiresAt": key.ExpiresAt, "revokedAt": key.RevokedAt,
		"lastUsedAt": key.LastUsedAt, "requestCount": requests, "usedCredits": credits.FormatMicroCredits(usedMicro),
	}
}

func registerAPIKeyRoutes(router *gin.Engine, deps *Deps) {
	group := router.Group("/console/api/api-keys", func(c *gin.Context) {
		// Cookie 是管理端的唯一凭据。混入请求头会让全局来源守卫按无 Cookie 的认证方式跳过校验。
		if c.GetHeader("Authorization") != "" || c.GetHeader("X-API-Key") != "" {
			c.AbortWithStatusJSON(http.StatusForbidden, fail(http.StatusForbidden, "API 密钥管理仅接受控制台会话"))
			return
		}
		c.Next()
	})

	group.GET("", func(c *gin.Context) {
		ctx := c.Request.Context()
		user, ok := requireConsoleUser(ctx, deps, c)
		if !ok {
			return
		}
		keys, err := deps.Store.ListAPIKeys(ctx, user.ID)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		result := make([]gin.H, 0, len(keys))
		for _, key := range keys {
			result = append(result, apiKeyPublic(key.APIKeyRecord, key.Requests, key.CreditsMicro))
		}
		c.JSON(http.StatusOK, okData(gin.H{"keys": result, "baseUrl": apiKeyBaseURL(deps.Env.GatewayAPIBaseURL)}))
	})

	group.POST("", func(c *gin.Context) {
		ctx := c.Request.Context()
		user, ok := requireConsoleUser(ctx, deps, c)
		if !ok {
			return
		}
		body, ok := readObjectBodyLimited(c, 4<<10)
		if !ok {
			c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "请求参数不合法"))
			return
		}
		if !rejectUnknownFields(c, body, append([]string{"name", "expiresInDays"}, apiKeyLimitFields...)...) {
			return
		}
		limits, limitErr := applyAPIKeyLimits(body, store.APIKeyLimits{})
		if limitErr != "" {
			c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, limitErr))
			return
		}
		name, _ := body["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" || utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) {
			c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "密钥名称须为 1 至 80 个字符"))
			return
		}
		now := deps.Now().UTC().Truncate(time.Microsecond)
		expires := now.Add(90 * 24 * time.Hour)
		expiresAt := &expires
		if value, present := body["expiresInDays"]; present {
			if value == nil {
				expiresAt = nil
			} else {
				days, valid := value.(float64)
				if !valid || days < 1 || days > 365 || days != math.Trunc(days) {
					c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "有效期须为 1 至 365 天的整数，永久使用 null"))
					return
				}
				expires = now.Add(time.Duration(days) * 24 * time.Hour)
			}
		}
		account, err := deps.Store.EnsurePersonalAccount(ctx, user.ID)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if account == nil || account.DisabledAt != nil {
			c.JSON(http.StatusForbidden, fail(http.StatusForbidden, "个人消费账户不可用"))
			return
		}
		secret := crypto.GeneratePersonalAPIKey()
		record := store.APIKeyRecord{
			ID: uuid.NewString(), UserID: user.ID, BillingAccountID: account.ID, Name: name,
			TokenHash: crypto.HashToken(secret), TokenHint: secret[len(secret)-6:], CreatedAt: now, ExpiresAt: expiresAt,
			APIKeyLimits: limits,
		}
		if err := deps.Store.CreateAPIKey(ctx, record); err != nil {
			if errors.Is(err, store.ErrPersonalAccountForbidden) {
				c.JSON(http.StatusForbidden, fail(http.StatusForbidden, "账号或个人消费账户不可用"))
				return
			}
			internalError(c, deps, err)
			return
		}
		writeAudit(ctx, deps, user, "api_key.create", "api_key", record.ID, nil)
		c.JSON(http.StatusCreated, okData(gin.H{"key": apiKeyPublic(record, 0, 0), "secret": secret}))
	})

	// 编辑限制：请求体里出现的字段才会被改写，缺省字段保持原值，null 清除对应限制。
	group.PATCH("/:id/limits", func(c *gin.Context) {
		ctx := c.Request.Context()
		user, ok := requireConsoleUser(ctx, deps, c)
		if !ok {
			return
		}
		id := c.Param("id")
		if !uuidShape(id) {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		body, ok := readObjectBodyLimited(c, 16<<10)
		if !ok {
			c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "请求参数不合法"))
			return
		}
		if !rejectUnknownFields(c, body, apiKeyLimitFields...) {
			return
		}
		key, err := deps.Store.FindAPIKeyForUser(ctx, user.ID, id)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if key == nil || key.RevokedAt != nil {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		limits, limitErr := applyAPIKeyLimits(body, key.APIKeyLimits)
		if limitErr != "" {
			c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, limitErr))
			return
		}
		updated, err := deps.Store.UpdateAPIKeyLimits(ctx, user.ID, id, limits)
		if errors.Is(err, store.ErrInvalidInput) {
			c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "请求参数不合法"))
			return
		}
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if !updated {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		writeAudit(ctx, deps, user, "api_key.update_limits", "api_key", id, nil)
		c.JSON(http.StatusOK, okData(gin.H{"limits": apiKeyLimitsPublic(limits)}))
	})

	group.POST("/:id/revoke", func(c *gin.Context) {
		ctx := c.Request.Context()
		user, ok := requireConsoleUser(ctx, deps, c)
		if !ok {
			return
		}
		id := c.Param("id")
		if !uuidShape(id) {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		found, err := deps.Store.RevokeAPIKey(ctx, user.ID, id, deps.Now().UTC())
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if !found {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		writeAudit(ctx, deps, user, "api_key.revoke", "api_key", id, nil)
		c.JSON(http.StatusOK, okData(gin.H{"revoked": true}))
	})

	group.GET("/:id/usage", func(c *gin.Context) {
		ctx := c.Request.Context()
		user, ok := requireConsoleUser(ctx, deps, c)
		if !ok {
			return
		}
		id := c.Param("id")
		if !uuidShape(id) {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		key, err := deps.Store.FindAPIKeyForUser(ctx, user.ID, id)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if key == nil {
			c.JSON(http.StatusNotFound, fail(http.StatusNotFound, "API 密钥不存在"))
			return
		}
		limit := int64(20)
		if raw, present := c.GetQuery("limit"); present {
			limit, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || limit < 1 || limit > 100 {
				c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "每页数量须为 1 至 100"))
				return
			}
		}
		pageLimit := limit + 1
		filter := store.UsageFilter{TeamID: key.BillingAccountID, UserID: user.ID, APIKeyID: key.ID, Limit: &pageLimit, OmitPriceSnapshot: true}
		if cursor := c.Query("cursor"); cursor != "" {
			createdAt, cursorID, valid := decodeUsageCursor(cursor)
			parsed, parseErr := time.Parse(time.RFC3339Nano, createdAt)
			if !valid || parseErr != nil {
				c.JSON(http.StatusBadRequest, fail(http.StatusBadRequest, "分页游标不合法"))
				return
			}
			filter.CursorCreatedAt = &parsed
			filter.CursorID = cursorID
		}
		rows, err := deps.Store.ListUsage(ctx, filter)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		var nextCursor *string
		if int64(len(rows)) > limit {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			cursor := encodeUsageCursor(last.CreatedAt, last.ID)
			nextCursor = &cursor
		}
		logs := make([]gin.H, 0, len(rows))
		for _, row := range rows {
			logs = append(logs, gin.H{
				"id": row.ID, "requestId": row.RequestID, "requestedAt": row.CreatedAt,
				"modelId": row.Model, "status": row.Status, "inputTokens": row.InputTokens,
				"outputTokens": row.OutputTokens, "credits": credits.FormatMicroCredits(row.CreditsMicro),
			})
		}
		c.JSON(http.StatusOK, okData(gin.H{"logs": logs, "nextCursor": nextCursor}))
	})
}
