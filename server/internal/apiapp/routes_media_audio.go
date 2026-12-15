package apiapp

import (
	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/media"
)

const audioBase = "/api/v1/media/audio"

func registerAudioGenerationRoutes(router *gin.Engine, deps *Deps) {
	s := deps.Media
	router.GET(audioBase+"/catalog", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		model, err := s.AudioModel(c.Request.Context(), m.Team.ID)
		if err != nil {
			generationError(c, deps, "audio", err)
			return
		}
		models := []gin.H{}
		if model != nil {
			models = append(models, gin.H{"modelId": model.ID, "name": model.Name, "priceMicroPerSecond": model.PriceMicro, "outputFormat": "wav", "maxDurationMs": media.SeedAudioMaxDurationMS})
		}
		publicMediaData(c, deps, gin.H{"userId": a.User.ID, "teamId": m.Team.ID, "models": models})
	})
	router.POST(audioBase+"/generations/quote", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var r media.AudioParameters
		if !decodeMediaBody(c, &r, "audio_input_invalid") {
			return
		}
		// 独立音频没有使用内部型号的旧客户端，只接受目录已签发的公开别名。
		alias := r.ModelID
		if !resolveMediaBodyAliases(c, &r) {
			return
		}
		if r.ModelID == alias {
			generationError(c, deps, "audio", media.ErrBatchModel)
			return
		}
		q, err := s.QuoteAudio(c.Request.Context(), m.Team.ID, r)
		if err != nil {
			generationError(c, deps, "audio", err)
			return
		}
		issueGenerationQuote(c, deps, "audio", a.User.ID, m.Team.ID, a.Device.ID, q)
	})
	router.POST(audioBase+"/generations", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body struct {
			OperationID        string `json:"operationId"`
			Prompt             string `json:"prompt"`
			ExpectedQuoteMicro int64  `json:"expectedQuoteMicro"`
			ConfirmationToken  string `json:"confirmationToken"`
		}
		if !decodeMediaBody(c, &body, "audio_input_invalid") {
			return
		}
		q, ok := verifyGenerationQuote(c, deps, "audio", body.ConfirmationToken, a.User.ID, m.Team.ID, a.Device.ID)
		if !ok {
			return
		}
		if body.OperationID != q.Params.OperationID || body.ExpectedQuoteMicro != q.QuoteMicro {
			c.JSON(409, fail(409, "audio_confirmation_invalid"))
			return
		}
		p, err := s.CreateAudio(c.Request.Context(), m.Team.ID, a.User.ID, a.Device.ID, q, body.Prompt)
		if err != nil {
			generationError(c, deps, "audio", err)
			return
		}
		generationReceipt(c, deps, p)
	})
	registerGenerationReads(router, deps, audioBase, "audio", s.GetAudio)
}
