package apiapp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const (
	shareTTL      = 24 * time.Hour
	shareMaxRows  = 500
	shareMaxBytes = 4 << 20
)

func shareSiteHeaders(deps *Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/api/v1/shares/") || path == "/api/v1/platform/auth/init" || strings.HasPrefix(path, "/api/v1/platform/auth/poll/") {
			c.Header("Cache-Control", "no-store")
			if strings.HasPrefix(path, "/api/v1/shares/") && deps.Env.PublicShareOrigin == "" {
				c.AbortWithStatusJSON(503, fail(3200, "分享站点尚未配置"))
				return
			}
			c.Writer.Header().Add("Vary", "Origin")
			if origin := c.GetHeader("Origin"); origin != "" && origin == deps.Env.PublicShareOrigin {
				c.Header("Access-Control-Allow-Origin", origin)
				if c.Request.Method == http.MethodOptions {
					c.Header("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
					c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Request-ID")
					c.AbortWithStatus(204)
					return
				}
			}
		}
		c.Next()
	}
}
func shareOK(c *gin.Context, data any) { c.JSON(200, gin.H{"code": 0, "msg": "", "data": data}) }
func shareOwnerID(c *gin.Context, deps *Deps, required bool) (string, bool) {
	device, err := authenticateDevice(c.Request.Context(), deps, c)
	if err != nil {
		internalError(c, deps, err)
		return "", false
	}
	if device != nil {
		return device.User.ID, true
	}
	if required || readBearerToken(c) != "" {
		c.JSON(401, fail(3201, "请登录门道账号"))
		return "", false
	}
	return "", true
}
func readShareRequest(c *gin.Context, limit int64, value any) (json.RawMessage, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err != nil {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			c.JSON(413, fail(3209, "分享内容超过限制"))
		} else {
			c.JSON(400, fail(3001, "读取分享请求失败"))
		}
		return nil, false
	}
	if !contracts.DecodeShareRequest(raw, value) {
		c.JSON(400, fail(3001, "分享请求格式无效"))
		return nil, false
	}
	return raw, true
}
func shareNotFound(c *gin.Context) { c.JSON(404, fail(3211, "未找到分享")) }
func shareExpired(c *gin.Context)  { c.JSON(410, fail(3212, "分享已过期")) }
func shareRecord(deps *Deps, s *store.ConversationShare) gin.H {
	return gin.H{"share_code": s.Code, "share_url": strings.TrimRight(deps.Env.PublicShareOrigin, "/") + "/share/" + s.Code, "access_mode": s.AccessMode, "expires_at": s.ExpiresAt.UnixMilli()}
}
func registerConversationShareRoutes(router *gin.Engine, deps *Deps) {
	routes := router.Group("/api/v1/shares")
	routes.GET("/capabilities", func(c *gin.Context) {
		if _, ok := shareOwnerID(c, deps, true); !ok {
			return
		}
		caps := shareArtifactCapabilities()
		caps["ttl_ms"] = shareTTL.Milliseconds()
		caps["max_rows"] = shareMaxRows
		caps["max_payload_bytes"] = shareMaxBytes
		caps["schema_version"] = 1
		caps["access_modes"] = []string{"private", "public_readonly", "public_importable"}
		shareOK(c, caps)
	})
	routes.POST("/preparations", func(c *gin.Context) {
		owner, ok := shareOwnerID(c, deps, true)
		if !ok {
			return
		}
		var req contracts.SharePreparation
		if _, ok := readShareRequest(c, shareMaxBytes, &req); !ok {
			return
		}
		if !req.Valid() {
			c.JSON(400, fail(3001, "分享准备请求无效"))
			return
		}
		if *req.ArtifactCount > store.ConversationShareMaxArtifactCount {
			c.JSON(413, fail(3209, "附件过多"))
			return
		}
		now := deps.Now().Truncate(time.Millisecond)
		input := store.ConversationShare{ID: uuid.NewString(), Code: uuid.NewString(), OwnerID: owner, RequestID: req.RequestID, Title: req.Title, AccessMode: req.Mode, PayloadSHA256: req.PayloadSHA256, ArtifactCount: *req.ArtifactCount, CreatedAt: now, ExpiresAt: now.Add(shareTTL)}
		s, err := deps.Store.PrepareConversationShare(c.Request.Context(), input)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		// 同一请求撞上另一事务后，查询获胜记录前清理器可能已回收过期分享。
		if s == nil {
			shareExpired(c)
			return
		}
		if s.AccessMode != req.Mode || s.Title != req.Title || s.ArtifactCount != *req.ArtifactCount || s.PayloadSHA256 != req.PayloadSHA256 {
			c.JSON(409, fail(3001, "同一发布请求的内容已变更"))
			return
		}
		if !now.Before(s.ExpiresAt) {
			shareExpired(c)
			return
		}
		result := gin.H{"status": "preparing", "preparation_id": s.ID, "expires_at": s.ExpiresAt.UnixMilli(), "access_mode": s.AccessMode}
		if s.Rows != nil {
			result["status"] = "confirmed"
			result["share"] = shareRecord(deps, s)
		}
		shareOK(c, result)
	})
	routes.POST("/preparations/:id/confirm", func(c *gin.Context) {
		owner, ok := shareOwnerID(c, deps, true)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		s, err := deps.Store.GetConversationShare(ctx, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if s == nil || s.OwnerID != owner {
			shareNotFound(c)
			return
		}
		if !deps.Now().Before(s.ExpiresAt) {
			shareExpired(c)
			return
		}
		var req contracts.ShareConfirmation
		raw, ok := readShareRequest(c, shareMaxBytes, &req)
		if !ok {
			return
		}
		if code := req.Validate(shareMaxRows); code != 0 {
			c.JSON(400, fail(code, "分享投影或确认信息无效"))
			return
		}
		digest, err := contracts.ConversationShareDigest(raw)
		if err != nil || digest != s.PayloadSHA256 {
			c.JSON(409, fail(3205, "分享内容与准备记录不一致"))
			return
		}
		integrity, err := json.Marshal(req.Integrity)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		s, err = deps.Store.ConfirmConversationShare(ctx, s.ID, owner, req.Projection.Rows, integrity, deps.Now())
		switch {
		case errors.Is(err, store.ErrConversationShareConflict):
			c.JSON(409, fail(3210, "上传的附件与准备记录不一致"))
		case errors.Is(err, store.ErrConversationShareNotFound):
			shareNotFound(c)
		case err != nil:
			internalError(c, deps, err)
		default:
			shareOK(c, shareRecord(deps, s))
		}
	})
	routes.GET("/:code/preview", readConversationShare(deps, false))
	routes.POST("/:code/continuation", readConversationShare(deps, true))
}
func readConversationShare(deps *Deps, continuation bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !allowPublicRead(c, deps, "conversation-share") {
			return
		}
		owner, ok := shareOwnerID(c, deps, false)
		if !ok {
			return
		}
		s, err := deps.Store.GetPublishedConversationShare(c.Request.Context(), c.Param("code"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if s == nil {
			shareNotFound(c)
			return
		}
		if s.AccessMode == "private" {
			if owner == "" {
				c.JSON(401, fail(3213, "请登录分享者的门道账号"))
				return
			}
			if s.OwnerID != owner {
				shareNotFound(c)
				return
			}
		}
		if !deps.Now().Before(s.ExpiresAt) {
			shareExpired(c)
			return
		}
		meta := gin.H{"title": s.Title, "access_mode": s.AccessMode, "created_at": s.CreatedAt.UnixMilli(), "expires_at": s.ExpiresAt.UnixMilli()}
		result := gin.H{"schema_version": 1, "share": meta, "rows": s.Rows, "integrity": s.Integrity}
		if continuation {
			if s.AccessMode == "public_readonly" {
				c.JSON(403, fail(3214, "分享仅供查看"))
				return
			}
			var req contracts.ShareContinuation
			if _, ok := readShareRequest(c, shareMaxBytes, &req); !ok {
				return
			}
			if req.Version != 1 || strings.TrimSpace(req.RequestID) == "" {
				c.JSON(400, fail(3001, "导入请求无效"))
				return
			}
			// The receipt is an idempotency identifier. Every content request checks access independently.
			parts, _ := json.Marshal([]string{s.ID, owner, req.RequestID})
			id := sha256.Sum256(parts)
			result["import_grant_id"] = hex.EncodeToString(id[:])
			result["import_grant_expires_at"] = s.ExpiresAt.UnixMilli()
			meta["share_id"] = s.ID
		}
		artifacts, err := shareArtifactsForRead(c, deps, s, continuation)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		result["artifacts"] = artifacts
		shareOK(c, result)
	}
}
