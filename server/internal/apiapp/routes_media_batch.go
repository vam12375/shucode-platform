package apiapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/media"
)

const batchBase = "/api/v1/media/batch"

type generationClaims struct {
	Entry                    string
	UserID, TeamID, DeviceID string
	ExpiresAt                int64
	Quote                    media.BatchQuote
}

func verifyGenerationQuote(c *gin.Context, deps *Deps, entry, token, user, team, device string) (media.BatchQuote, bool) {
	if deps.SecretBox == nil {
		c.JSON(503, fail(503, "media_confirmation_unavailable"))
		return media.BatchQuote{}, false
	}
	var claim generationClaims
	raw, err := deps.SecretBox.Decrypt(token)
	if err != nil || json.Unmarshal([]byte(raw), &claim) != nil || claim.UserID != user || claim.TeamID != team || claim.DeviceID != device || claim.Quote.QuoteMicro <= 0 {
		c.JSON(409, fail(409, entry+"_confirmation_invalid"))
		return media.BatchQuote{}, false
	}
	// 旧版批次票据没有入口字段，仅允许在原入口使用。
	if claim.Entry == "" {
		claim.Entry = "batch"
	}
	if claim.Entry != entry || (claim.Quote.AudioConfig != nil) != (entry == "audio") {
		c.JSON(409, fail(409, entry+"_confirmation_invalid"))
		return media.BatchQuote{}, false
	}
	if deps.Now().UnixMilli() >= claim.ExpiresAt {
		c.JSON(409, fail(409, entry+"_quote_expired"))
		return media.BatchQuote{}, false
	}
	return claim.Quote, true
}
func batchError(c *gin.Context, deps *Deps, err error) {
	generationError(c, deps, "batch", err)
}

func generationError(c *gin.Context, deps *Deps, entry string, err error) {
	switch {
	case errors.Is(err, media.ErrInvalid):
		c.JSON(422, fail(422, entry+"_input_invalid"))
	case errors.Is(err, media.ErrPortrait):
		c.JSON(422, fail(422, media.ErrPortrait.Error()))
	case errors.Is(err, media.ErrBatchModel):
		c.JSON(422, fail(422, entry+"_model_unavailable"))
	case errors.Is(err, media.ErrBatchSource):
		c.JSON(422, fail(422, err.Error()))
	case errors.Is(err, media.ErrBatchPrice):
		c.JSON(409, fail(409, err.Error()))
	case errors.Is(err, media.ErrConflict):
		c.JSON(409, fail(409, entry+"_operation_conflict"))
	default:
		internalError(c, deps, err)
	}
}

func generationReceipt(c *gin.Context, deps *Deps, p *media.Project) {
	status := media.AgentGenerationStatus(p.Status)
	if p.Status == "reconciliation_required" {
		status = p.Status
	}
	value := gin.H{"operationId": p.Agent.RequestID, "status": status, "quoteMicro": p.QuoteMicro}
	if status == "completed" || status == "failed" || status == "cancelled" {
		value["chargedMicro"] = p.ChargedMicro
	}
	if status == "completed" && p.OutputAssetID != "" {
		value["assetId"] = p.OutputAssetID
		if p.Agent.Entry == "audio" && len(p.Shots) == 1 {
			value["billedDurationMs"] = p.Shots[0].AudioDurationMS
		}
	}
	if status == "failed" {
		value["error"] = publicAgentGenerationError(p.Error)
	}
	publicMediaData(c, deps, value)
}

func issueGenerationQuote(c *gin.Context, deps *Deps, entry, user, team, device string, quote media.BatchQuote) {
	if deps.SecretBox == nil {
		c.JSON(503, fail(503, "media_confirmation_unavailable"))
		return
	}
	claim := generationClaims{Entry: entry, UserID: user, TeamID: team, DeviceID: device, ExpiresAt: deps.Now().UnixMilli() + 300000, Quote: quote}
	payload, err := json.Marshal(claim)
	if err != nil {
		internalError(c, deps, err)
		return
	}
	token, err := deps.SecretBox.Encrypt(string(payload))
	if err != nil {
		internalError(c, deps, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, okData(gin.H{"operationId": quote.Params.OperationID, "quoteMicro": quote.QuoteMicro, "expiresAt": claim.ExpiresAt, "confirmationToken": token}))
}

func registerBatchGenerationRoutes(router *gin.Engine, deps *Deps) {
	s := deps.Media
	router.GET(batchBase+"/scope", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(200, okData(gin.H{"userId": a.User.ID, "teamId": m.Team.ID}))
	})
	router.GET(batchBase+"/catalog", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		models, err := s.BatchModels(c.Request.Context(), m.Team.ID)
		if err != nil {
			batchError(c, deps, err)
			return
		}
		visual := []media.Model{}
		audio := []gin.H{}
		for _, model := range models {
			if model.Kind == "audio" {
				audio = append(audio, gin.H{"modelId": model.ID, "name": model.Name, "priceMicroPerSecond": model.PriceMicro})
			} else {
				visual = append(visual, model)
			}
		}
		publicMediaData(c, deps, gin.H{"userId": a.User.ID, "teamId": m.Team.ID, "models": publicVideoModelsWithPortraits(c, s, m.Team.ID, visual), "audio": audio})
	})
	router.POST(batchBase+"/generations/quote", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var request media.BatchParameters
		if !mediaBody(c, &request) {
			return
		}
		quote, err := s.QuoteBatch(c.Request.Context(), m.Team.ID, request)
		if err != nil {
			batchError(c, deps, err)
			return
		}
		issueGenerationQuote(c, deps, "batch", a.User.ID, m.Team.ID, a.Device.ID, quote)
	})
	router.POST(batchBase+"/references", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		q, ok := verifyGenerationQuote(c, deps, "batch", c.GetHeader("X-Batch-Confirmation"), a.User.ID, m.Team.ID, a.Device.ID)
		if !ok {
			return
		}
		index, err := strconv.Atoi(c.Query("index"))
		if err != nil || index < 0 || index >= len(q.Params.ReferenceSHA256) {
			batchError(c, deps, media.ErrInvalid)
			return
		}
		ctx := c.Request.Context()
		latest, err := s.QuoteBatch(ctx, m.Team.ID, q.Params)
		if err != nil {
			batchError(c, deps, err)
			return
		}
		if latest.ModelDigest != q.ModelDigest || latest.QuoteMicro != q.QuoteMicro {
			batchError(c, deps, media.ErrBatchPrice)
			return
		}
		extendUploadReadDeadline(c)
		file, err := media.StageUpload(depsUploadSpoolRoot(deps), http.MaxBytesReader(c.Writer, c.Request.Body, 30<<20), 30<<20)
		if err != nil {
			c.JSON(413, fail(413, "batch_upload_limit"))
			return
		}
		defer file.Remove()
		if file.SHA256() != q.Params.ReferenceSHA256[index] || !strings.HasPrefix(file.MIME(), "image/") {
			batchError(c, deps, media.ErrBatchSource)
			return
		}
		asset, err := s.UploadCanvasFileForUser(ctx, m.Team.ID, "reference-"+strconv.Itoa(index+1), "batch", file, mediaAssetActor(a, m), false)
		if err != nil {
			batchError(c, deps, err)
			return
		}
		c.JSON(200, okData(gin.H{"assetId": asset.ID}))
	})
	router.POST(batchBase+"/generations", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body struct {
			OperationID        string   `json:"operationId"`
			Prompt             string   `json:"prompt"`
			AssetIDs           []string `json:"assetIds"`
			ExpectedQuoteMicro int64    `json:"expectedQuoteMicro"`
			ConfirmationToken  string   `json:"confirmationToken"`
		}
		if !mediaBody(c, &body) {
			return
		}
		q, ok := verifyGenerationQuote(c, deps, "batch", body.ConfirmationToken, a.User.ID, m.Team.ID, a.Device.ID)
		if !ok {
			return
		}
		if body.OperationID != q.Params.OperationID || q.QuoteMicro != body.ExpectedQuoteMicro || body.AssetIDs == nil {
			c.JSON(409, fail(409, "batch_confirmation_invalid"))
			return
		}
		p, err := s.CreateBatch(c.Request.Context(), m.Team.ID, a.User.ID, a.Device.ID, q, body.Prompt, body.AssetIDs)
		if err != nil {
			batchError(c, deps, err)
			return
		}
		generationReceipt(c, deps, p)
	})
	registerGenerationReads(router, deps, batchBase, "batch", s.GetBatch)
	registerBatchAudioConfig(router, deps)
}

func registerGenerationReads(router *gin.Engine, deps *Deps, base, entry string, lookup func(context.Context, string, string, string) (*media.Project, error)) {
	s := deps.Media
	read := func(c *gin.Context) *media.Project {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return nil
		}
		p, err := lookup(c.Request.Context(), m.Team.ID, a.User.ID, c.Param("operation"))
		if err != nil {
			generationError(c, deps, entry, err)
			return nil
		}
		if p == nil {
			c.JSON(404, fail(404, entry+"_operation_not_found"))
			return nil
		}
		return p
	}
	router.GET(base+"/generations/:operation", func(c *gin.Context) {
		if p := read(c); p != nil {
			generationReceipt(c, deps, p)
		}
	})
	router.GET(base+"/generations/:operation/output/:asset", func(c *gin.Context) {
		p := read(c)
		if p == nil {
			return
		}
		if p.Status == "completed" && p.OutputAssetID == c.Param("asset") {
			assets, err := s.Repo.Assets(c.Request.Context(), p.TeamID)
			if err != nil {
				generationError(c, deps, entry, err)
				return
			}
			for _, asset := range assets {
				if asset.ID != p.OutputAssetID || asset.Kind != p.Agent.Kind || asset.Checksum == "" {
					continue
				}
				c.Header("Cache-Control", "no-store")
				c.Header("Content-Type", asset.Mime)
				c.Header("X-Content-SHA256", asset.Checksum)
				c.Header("X-Content-Type-Options", "nosniff")
				c.File(s.Blobs.Path(p.TeamID, asset.ID))
				return
			}
		}
		c.JSON(404, fail(404, entry+"_output_not_found"))
	})
}

func registerBatchAudioConfig(router *gin.Engine, deps *Deps) {
	const path = "/console/api/media/batch-audio"
	router.GET(path, func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		raw, err := deps.Store.GetConfigValue(c.Request.Context(), media.BatchAudioKey)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		setMediaCatalogHeaders(c, raw)
		c.JSON(200, okData(json.RawMessage(raw)))
	})
	router.PUT(path, func(c *gin.Context) {
		actor, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		var value *media.BatchAudioConfig
		if !mediaBody(c, &value) {
			return
		}
		ctx := c.Request.Context()
		if value != nil {
			if !value.Valid() {
				batchError(c, deps, media.ErrInvalid)
				return
			}
			provider, err := deps.Store.GetUpstreamProvider(ctx, value.ProviderID)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			if provider == nil || !strings.HasSuffix(strings.TrimRight(provider.BaseURL, "/"), "/api/v3") {
				batchError(c, deps, media.ErrBatchModel)
				return
			}
			models, _, err := deps.Media.Repo.ModelCatalog(ctx)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			for _, m := range models {
				if m.ID == value.ID {
					batchError(c, deps, media.ErrInvalid)
					return
				}
			}
		}
		raw, err := deps.Store.GetConfigValue(ctx, media.BatchAudioKey)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		match := c.GetHeader("If-Match")
		if match == "" {
			c.JSON(428, fail(428, "batch_config_version_required"))
			return
		}
		if match != mediaCatalogETag(raw) {
			c.JSON(409, fail(409, "batch_config_changed"))
			return
		}
		data, err := json.Marshal(value)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		changed, err := deps.Store.CompareAndSwapConfigValue(ctx, media.BatchAudioKey, raw, data)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if !changed {
			c.JSON(409, fail(409, "batch_config_changed"))
			return
		}
		writeAudit(ctx, deps, actor, "media.batch-audio.update", "media_catalog", media.BatchAudioKey, gin.H{"enabled": value != nil})
		setMediaCatalogHeaders(c, data)
		c.JSON(200, okData(value))
	})
}
