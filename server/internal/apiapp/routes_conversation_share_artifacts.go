package apiapp

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const shareArtifactURLTTL = 10 * time.Minute

func registerConversationShareArtifactRoutes(router *gin.Engine, deps *Deps) {
	router.POST("/api/v1/shares/preparations/:id/artifacts", func(c *gin.Context) { uploadShareArtifact(c, deps) })
	router.GET("/api/v1/shares/:code/artifacts/:artifactID", func(c *gin.Context) { downloadShareArtifact(c, deps) })
}
func uploadShareArtifact(c *gin.Context, deps *Deps) {
	owner, ok := shareOwnerID(c, deps, true)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	id := c.Param("id")
	share, err := deps.Store.GetConversationShare(ctx, id)
	if err != nil {
		internalError(c, deps, err)
		return
	}
	if share == nil || share.OwnerID != owner || !deps.Now().Before(share.ExpiresAt) {
		c.JSON(404, fail(3211, "share unavailable"))
		return
	}
	if share.Rows != nil || share.ArtifactCount == 0 {
		c.JSON(409, fail(3210, "preparation not accepting artifacts"))
		return
	}
	extendUploadReadDeadline(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, store.ConversationShareMaxArtifactBytes+(128<<10))
	form, err := parseStreamedMultipart(c.Request, depsUploadSpoolRoot(deps), store.ConversationShareMaxArtifactBytes, 64<<10)
	if err != nil {
		if isUploadTooLargeErr(err) {
			c.JSON(413, fail(3209, "artifact too large"))
		} else {
			c.JSON(400, fail(3001, "invalid multipart upload"))
		}
		return
	}
	defer form.RemoveAll()
	if len(form.Values) != 1 || len(form.Values["descriptor"]) != 1 || len(form.Files) != 1 || len(form.Files["file"]) != 1 {
		c.JSON(400, fail(3001, "expected descriptor and file"))
		return
	}
	uploaded := form.Files["file"][0]
	raw := json.RawMessage(form.Values["descriptor"][0])
	if uploaded.Size > store.ConversationShareMaxArtifactBytes || len(raw) > 64<<10 {
		c.JSON(413, fail(3209, "artifact too large"))
		return
	}
	file, err := uploaded.Open()
	if err != nil {
		internalError(c, deps, err)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		internalError(c, deps, err)
		return
	}
	d, err := parseShareArtifact(raw, data)
	if errors.Is(err, errShareArtifactIntegrity) {
		c.JSON(422, fail(3210, err.Error()))
		return
	}
	if err != nil {
		c.JSON(422, fail(3208, err.Error()))
		return
	}
	err = deps.Store.PutConversationShareArtifact(ctx, id, owner, store.ConversationShareArtifact{ID: d.ID, Descriptor: raw, Data: data}, deps.Now())
	switch {
	case errors.Is(err, store.ErrConversationShareNotFound):
		c.JSON(404, fail(3211, "share unavailable"))
	case errors.Is(err, store.ErrConversationShareConflict):
		c.JSON(409, fail(3210, "artifact conflicts with preparation"))
	case errors.Is(err, store.ErrConversationShareArtifactSize):
		c.JSON(413, fail(3209, "artifact too large"))
	case err != nil:
		internalError(c, deps, err)
	default:
		shareOK(c, gin.H{"artifact_id": d.ID, "sha256": d.Hash, "size_bytes": len(data), "status": "uploaded", "safety_status": "format_checked"})
	}
}

func shareArtifactMAC(deps *Deps, code, id, expires string) string {
	mac := hmac.New(sha256.New, []byte(deps.Media.Blobs.SigningKey))
	// This capability can never be reused as a token for another signed media route.
	mac.Write([]byte("conversation-share-v1\x00" + code + "\x00" + id + "\x00" + expires))
	return hex.EncodeToString(mac.Sum(nil))
}
func shareArtifactsForRead(c *gin.Context, deps *Deps, share *store.ConversationShare, continuation bool) ([]gin.H, error) {
	records, err := deps.Store.ListConversationShareArtifactDescriptors(c.Request.Context(), share.ID)
	if err != nil {
		return nil, err
	}
	expires := deps.Now().Add(shareArtifactURLTTL)
	if expires.After(share.ExpiresAt) {
		expires = share.ExpiresAt
	}
	stamp := strconv.FormatInt(expires.UnixMilli(), 10)
	result := make([]gin.H, 0, len(records))
	for _, record := range records {
		var entry gin.H
		if err := json.Unmarshal(record.Descriptor, &entry); err != nil {
			return nil, err
		}
		link := strings.TrimRight(deps.Env.PublicAPIOrigin, "/") + "/api/v1/shares/" + url.PathEscape(share.Code) + "/artifacts/" + url.PathEscape(record.ID) + "?expires=" + stamp + "&signature=" + shareArtifactMAC(deps, share.Code, record.ID, stamp)
		if continuation {
			entry["download_url"], entry["download_url_expires_at"] = link, expires.UnixMilli()
		} else {
			entry["url"], entry["url_expires_at"] = link, expires.UnixMilli()
		}
		result = append(result, entry)
	}
	return result, nil
}
func downloadShareArtifact(c *gin.Context, deps *Deps) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", "sandbox; default-src 'none'")
	code, id, expires := c.Param("code"), c.Param("artifactID"), c.Query("expires")
	stamp, err := strconv.ParseInt(expires, 10, 64)
	if err != nil || stamp <= deps.Now().UnixMilli() || !shareArtifactSafeID.MatchString(id) || !hmac.Equal([]byte(c.Query("signature")), []byte(shareArtifactMAC(deps, code, id, expires))) {
		c.Status(404)
		return
	}
	ctx := c.Request.Context()
	share, err := deps.Store.GetPublishedConversationShareMeta(ctx, code)
	if err != nil {
		internalError(c, deps, err)
		return
	}
	if share == nil || !deps.Now().Before(share.ExpiresAt) {
		c.Status(404)
		return
	}
	artifact, err := deps.Store.GetConversationShareArtifact(ctx, share.ID, id)
	if err != nil {
		internalError(c, deps, err)
		return
	}
	if artifact == nil {
		c.Status(404)
		return
	}
	var d shareArtifactUploadDescriptor
	if err = json.Unmarshal(artifact.Descriptor, &d); err != nil {
		internalError(c, deps, err)
		return
	}
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.Name}))
	c.Data(http.StatusOK, d.MIME, artifact.Data)
}
