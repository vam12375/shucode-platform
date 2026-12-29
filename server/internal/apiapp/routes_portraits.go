package apiapp

import (
	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/media"
)

func publicVideoModelsWithPortraits(c *gin.Context, s *media.Service, team string, models []media.Model) []gin.H {
	result := publicMediaModels(models)
	supported := s.PortraitModelIDs(c.Request.Context(), team, models)
	for i, m := range models {
		if m.NanoBananaTask() == "generate" && c.Query("nanoBanana3") != "1" {
			// 老版本对所有模型做整表校验，扩展比例和引用上限仅向声明支持的画布下发。
			result[i]["maxReferenceImages"] = 10
			result[i]["aspectRatios"] = legacyBananaRatios
			delete(result[i], "nanoBananaTask")
		}
		if supported[m.ID] {
			result[i]["privatePortraits"] = true
		}
	}
	return result
}
func registerPortraitRoute(router *gin.Engine, deps *Deps) {
	registerPortraitAdmin(router, deps)
	router.GET("/api/v1/media/portraits", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		c.Header("Cache-Control", "no-store")
		lib := deps.Media.Portraits
		ctx := c.Request.Context()
		d, loadErr := lib.Current(ctx)
		items, err := d.List(ctx, m.Team.ID, c.Query("refresh") == "1")
		if loadErr != nil || err != nil || d != nil && !lib.IsCurrent(ctx, d) {
			c.JSON(503, fail(503, "portrait_sync_failed"))
			return
		}
		c.JSON(200, okData(contracts.VideoPortraitCatalog{UserID: a.User.ID, TeamID: m.Team.ID, Configured: d.Enabled(m.Team.ID), Items: items}))
	})
}
