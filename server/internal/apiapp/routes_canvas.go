package apiapp

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func canPublishCanvas(c *gin.Context, deps *Deps, user, team string) bool {
	member, err := store.ResolveUserTeam(c.Request.Context(), deps.Store, user)
	return err == nil && member != nil && member.Team.ID == team
}

func registerCanvasGenerationRoutes(router *gin.Engine, deps *Deps) {
	router.POST("/api/v1/media/generations/:id/ack-local", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body map[string]any
		if !mediaBody(c, &body) {
			return
		}
		acks, valid := contracts.CanvasLocalAcks(body)
		id := c.Param("id")
		if !valid || len(id) != 36 || uuid.Validate(id) != nil {
			mediaError(c, deps, media.ErrInvalid)
			return
		}
		err := deps.Media.AcknowledgeCanvas(c.Request.Context(), m.Team.ID, a.User.ID, a.Device.ID, id, acks)
		switch {
		case errors.Is(err, media.ErrAssetForbidden):
			c.JSON(403, fail(403, "canvas_delivery_forbidden"))
		case errors.Is(err, media.ErrAssetNotFound):
			c.JSON(404, fail(404, "media_asset_not_found"))
		case err != nil:
			mediaError(c, deps, err)
		default:
			publicMediaData(c, deps, gin.H{"acknowledged": true})
		}
	})
	router.POST("/api/v1/media/generations/:id/publish", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body map[string]any
		if !mediaBody(c, &body) {
			return
		}
		source, valid := contracts.CanvasPublishSource(body)
		id := c.Param("id")
		if !valid || len(id) != 36 || uuid.Validate(id) != nil {
			mediaError(c, deps, media.ErrInvalid)
			return
		}
		// 消费账户可能是个人余额，不能据此推断团队素材库写权限。
		if !canPublishCanvas(c, deps, a.User.ID, m.Team.ID) {
			c.JSON(403, fail(403, "canvas_archive_forbidden"))
			return
		}
		p, err := deps.Media.PublishCanvasOutput(c.Request.Context(), m.Team.ID, a.User.ID, id, source)
		switch {
		case errors.Is(err, media.ErrAssetForbidden):
			c.JSON(403, fail(403, "canvas_archive_forbidden"))
		case errors.Is(err, media.ErrAssetNotFound):
			c.JSON(404, fail(404, "media_asset_not_found"))
		case err != nil:
			mediaError(c, deps, err)
		default:
			view := p.View()
			view.CanPublishToTeam = true
			publicMediaData(c, deps, view)
		}
	})
	router.POST("/api/v1/media/generations", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body struct {
			ID      string              `json:"id"`
			Request media.CanvasRequest `json:"request"`
		}
		if !mediaBody(c, &body) {
			return
		}
		p, e := deps.Media.CreateCanvas(c.Request.Context(), m.Team.ID, a.User.ID, a.Device.ID, body.ID, body.Request)
		if e != nil {
			mediaError(c, deps, e)
			return
		}
		publicMediaData(c, deps, p.View())
	})
}
