package apiapp

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func registerSeedreamReferenceRoutes(router *gin.Engine, deps *Deps) {
	// 模型引用有独立签名，不能用旧原件或用户短预览的签名换取其他规格。
	serve := func(c *gin.Context) {
		prepareSignedMediaResponse(c)
		s := deps.Media
		team, id, file := c.Param("team"), c.Param("id"), c.Param("file")
		q, ok := signedMediaQuery(c, true)
		if !ok || !s.Blobs.VerifySeedreamReference(team, id, file, q.Get("v"), q.Get("expires"), q.Get("signature")) {
			c.Status(http.StatusForbidden)
			return
		}
		asset, err := s.Repo.AssetByID(c.Request.Context(), team, id, false)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if asset == nil {
			c.Status(http.StatusNotFound)
			return
		}
		path, mime, err := s.Blobs.SeedreamReferenceFile(team, *asset, file, q.Get("v"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		serveSignedMediaFile(c, path, mime, "reference-"+file+"-"+q.Get("v"), q.Get("expires"))
	}
	const path = "/api/v1/media/blobs/:team/:id/:file"
	router.GET(path, serve)
	router.HEAD(path, serve)
}
