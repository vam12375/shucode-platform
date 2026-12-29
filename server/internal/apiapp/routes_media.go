package apiapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/credits"
	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/netguard"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

type mediaRecomposeRequest struct {
	Version   int64                      `json:"version"`
	RequestID string                     `json:"requestId"`
	Edit      media.VideoCompositionEdit `json:"edit"`
}

func (b *mediaRecomposeRequest) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 3 {
		return media.ErrInvalid
	}
	for _, key := range []string{"version", "requestId", "edit"} {
		if value, ok := fields[key]; !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return media.ErrInvalid
		}
	}
	type plain mediaRecomposeRequest
	var value plain
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	*b = mediaRecomposeRequest(value)
	return nil
}

func NewMediaService(deps *Deps) *media.Service {
	root := os.Getenv("MEDIA_STORAGE_DIR")
	if root == "" {
		root = "data/media"
	}
	key := deps.Env.PlatformSecretKey
	if key == "" {
		key = uuid.NewString()
	}
	client := deps.HTTPClient
	if client == nil {
		client = &http.Client{Transport: netguard.NewTransport(false), Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("redirect_forbidden") }}
	}
	blobClient := deps.MediaDownloadHTTPClient
	if blobClient == nil {
		blobClient = deps.HTTPClient
	}
	if blobClient == nil {
		blobClient = &http.Client{
			Transport:     client.Transport,
			Timeout:       10 * time.Minute,
			CheckRedirect: client.CheckRedirect,
		}
	}
	mediaOrigin := strings.TrimSpace(deps.Env.PublicMediaCDNOrigin)
	if mediaOrigin == "" {
		mediaOrigin = deps.Env.PublicAPIOrigin
	}
	s := &media.Service{Portraits: media.NewPortraitLibrary(deps.Store, deps.SecretBox, http.DefaultTransport), Repo: media.Repository{Store: deps.Store}, Blobs: media.Blobs{Root: root, Origin: strings.TrimRight(mediaOrigin, "/"), SigningKey: key, Client: blobClient}, WorkerID: uuid.NewString()}

	s.ArchiveCanvasOutput = newCanvasArchivePublisher(deps, s.Blobs)
	parserClient := media.NewReferenceHTTPClient(90 * time.Second)
	s.SourceParser = &media.SourceParser{Client: parserClient, ResolveKey: func(ctx context.Context) (string, error) {
		return resolveSourceParserKey(ctx, deps)
	}}
	s.Provider = func(ctx context.Context, m media.Model) (media.Provider, error) {
		p, e := deps.Store.GetUpstreamProvider(ctx, m.ProviderID)
		if e != nil {
			return media.Provider{}, e
		}
		if p == nil || !p.Enabled || deps.SecretBox == nil {
			return media.Provider{}, fmt.Errorf("media_provider_unavailable")
		}
		if m.RequiresTokonSeedance() && !media.TokonSeedanceProviderAvailable(p) {
			return media.Provider{}, fmt.Errorf("media_provider_unavailable")
		}
		if !media.TokonSeedreamProviderAvailable(m, p) || !media.TokonHappyWanProviderAvailable(m, p) {
			return media.Provider{}, fmt.Errorf("media_provider_unavailable")
		}
		key, e := deps.SecretBox.Decrypt(p.APIKeyCiphertext)
		if e != nil {
			return media.Provider{}, e
		}
		baseURL := p.BaseURL
		if m.TokonSeedream {
			baseURL = upstreamurl.TokonOrigin + "/v1"
		}
		if m.IsTokonHappyWan() {
			baseURL = upstreamurl.TokonOrigin
		}
		requestClient := client
		if m.Kind == "audio" {
			if !strings.HasSuffix(strings.TrimRight(baseURL, "/"), "/api/v3") || strings.TrimSpace(key) == "" {
				return media.Provider{}, fmt.Errorf("media_provider_unavailable")
			}
			// 文生音频同步返回整段结果，单独设置请求期限，保留原有网络与重定向约束并给租约留出落盘时间。
			timeout := 8 * time.Minute
			if p.TimeoutMs > 0 {
				timeout = min(timeout, time.Duration(p.TimeoutMs)*time.Millisecond)
			}
			requestClient = &http.Client{Transport: client.Transport, CheckRedirect: client.CheckRedirect, Jar: client.Jar, Timeout: timeout}
		}
		return media.Provider{BaseURL: baseURL, Key: key, Adapter: m.Adapter, Client: requestClient}, nil
	}
	return s
}
func mediaIdentity(c *gin.Context, deps *Deps) (*AuthenticatedDevice, *store.TeamMembership, bool) {
	a, e := authenticateDevice(c.Request.Context(), deps, c)
	if e != nil {
		internalError(c, deps, e)
		return nil, nil, false
	}
	if a == nil {
		c.JSON(401, fail(401, "请登录平台"))
		return nil, nil, false
	}
	// 会话绑定优先于当前默认 mode。Host 只通过受信 runtime header 注入 opaque binding；
	// Renderer/body 中的 teamId 或 x-session-id 不能改变媒体账本。无 binding 的旧客户端
	// 暂时沿用动态 mode 兼容路径，已绑定的新会话必须固定到创建时的钱包。
	bindingID := strings.TrimSpace(c.GetHeader("x-mendao-billing-binding"))
	var m *store.TeamMembership
	if bindingID != "" {
		binding, bindingErr := deps.Store.ResolveBillingSessionBinding(
			c.Request.Context(), bindingID, a.User.ID, a.Device.ID,
		)
		if bindingErr != nil {
			if !respondBillingBindingError(c, bindingErr) {
				internalError(c, deps, bindingErr)
			}
			return nil, nil, false
		}
		m, e = store.ResolveBillingBindingAccount(c.Request.Context(), deps.Store, binding)
		if e != nil {
			if !respondBillingBindingError(c, e) {
				internalError(c, deps, e)
			}
			return nil, nil, false
		}
	} else {
		// 媒体制作单按消费账本隔离；切换模式不能读取另一账户的制作单或改变已冻结费用。
		m, e = store.ResolveBillingAccount(c.Request.Context(), deps.Store, a.User.ID)
	}
	if e != nil || m == nil || m.Team.DisabledAt != nil {
		c.JSON(403, fail(403, "当前消费账户不可用，请检查个人/团队消费归属"))
		return nil, nil, false
	}
	c.Request = c.Request.WithContext(media.WithBillingIdentity(c.Request.Context(), media.BillingIdentity{BindingID: bindingID, DeviceID: a.Device.ID}))
	personal, e := deps.Store.IsPersonalAccountTeam(c.Request.Context(), m.Team.ID)
	if e != nil {
		internalError(c, deps, e)
		return nil, nil, false
	}
	if personal {
		m.Team.Name = "个人余额"
	}
	aliases, err := ensureMediaAliases(c.Request.Context(), deps.Store, nil)
	if err != nil {
		internalError(c, deps, err)
		return nil, nil, false
	}
	c.Set(mediaAliasesContextKey, aliases)
	return a, m, true
}

func mediaError(c *gin.Context, deps *Deps, e error) {
	if errors.Is(e, media.ErrCanvasToolPolicyDenied) {
		c.JSON(403, fail(403, "canvas_tool_not_allowed"))
		return
	}
	if errors.Is(e, media.ErrCanvasMediaQuoteLimit) {
		c.JSON(403, fail(403, "canvas_media_quote_exceeds_limit"))
		return
	}
	if errors.Is(e, media.ErrConflict) {
		c.JSON(409, fail(409, "制作单已更新，请刷新"))
		return
	}
	if errors.Is(e, media.ErrInvalid) {
		c.JSON(400, fail(400, "视频参数不合法"))
		return
	}
	deps.Logger.Warn("媒体操作失败", "error", e)
	c.JSON(422, fail(422, publicMediaErrorCode(e.Error())))
}
func registerMediaRoutes(router *gin.Engine, deps *Deps) {
	if deps.Media == nil {
		deps.Media = NewMediaService(deps)
	}
	s := deps.Media
	registerMediaLibraryRoutes(router, deps)
	registerMediaPreviewRoutes(router, deps)
	registerSeedreamReferenceRoutes(router, deps)
	registerMediaReferenceRoutes(router, deps)
	registerReferencePricingRoutes(router, deps)
	registerMediaAnalysisConfigRoutes(router, deps)
	registerMediaSourceRoutes(router, deps)
	registerCanvasGenerationRoutes(router, deps)
	registerMediaAgentGenerationRoutes(router, deps)
	registerPortraitRoute(router, deps)
	registerBatchGenerationRoutes(router, deps)
	registerAudioGenerationRoutes(router, deps)
	// 供应商会用 HEAD 探测参考媒体；复用 GET 验签与资产检查，避免合法媒体被误判为不可达。
	serveMediaBlob := func(c *gin.Context) {
		prepareSignedMediaResponse(c)
		team, id := c.Param("team"), c.Param("id")
		params, valid := signedMediaQuery(c, false)
		if !valid || !s.Blobs.Verify(team, id, params.Get("expires"), params.Get("signature")) {
			c.Status(403)
			return
		}
		asset, e := s.Repo.AssetByID(c.Request.Context(), team, id, true)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		if asset == nil {
			c.Status(404)
			return
		}
		version := asset.Checksum
		if version == "" {
			version = asset.ID
		}
		if params.Has("v") && params.Get("v") != version {
			c.Status(403)
			return
		}
		serveSignedMediaFile(c, s.Blobs.Path(team, id), asset.Mime, "blob-"+id+"-"+version, params.Get("expires"))
	}
	router.GET("/api/v1/media/blobs/:team/:id", serveMediaBlob)
	router.HEAD("/api/v1/media/blobs/:team/:id", serveMediaBlob)
	router.GET("/api/v1/media/overview", func(c *gin.Context) {
		// 目录变更通知要求补读当前投影；一年缓存只适用于不可变示例素材。
		c.Header("Cache-Control", "no-store")
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		models, e := s.Repo.Models(ctx)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		policy, e := deps.Store.GetTeamPolicy(ctx, m.Team.ID)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		canvasVersion := c.GetHeader("X-Mendao-Canvas-Version")
		happyWanCompatible := canvasVersion == "3"
		audioOnlyCompatible := happyWanCompatible || canvasVersion == "2"
		bananaCompatible := c.Query("nanoBanana3") == "1"
		allowed := []media.Model{}
		for _, model := range models {
			if !bananaCompatible && model.ImageTask != "" {
				continue
			}
			if store.TeamModelAllowed(policy, model.ID) && (happyWanCompatible || !model.IsTokonHappyWan()) {
				allowed = append(allowed, model)
			}
		}
		models = allowed
		overview, e := s.Repo.OverviewAssets(ctx, m.Team.ID, mediaAssetActor(a, m))
		if e != nil {
			internalError(c, deps, e)
			return
		}
		all, e := s.Repo.Projects(ctx, m.Team.ID)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		assets, library := overview.Assets, overview.Library
		deliveryAssets := make(map[string]media.Asset, len(assets))
		for i, asset := range assets {
			asset = s.Blobs.WithPreviewURL(m.Team.ID, asset)
			assets[i] = asset
			deliveryAssets[asset.ID] = asset
		}
		projects := []media.ProjectView{}
		generations := []media.ProjectView{}
		mayPublish := canPublishCanvas(c, deps, a.User.ID, m.Team.ID)
		for _, p := range all {
			// Agent 对话任务由独立接口按用户读取，不能混入团队级制作单或画布投影。
			if p.Agent != nil || p.TeamID != m.Team.ID {
				continue
			}
			// 旧客户端会整体验证目录及历史。新模型和超出旧画布上限的参数一起按版本下发。
			if !happyWanCompatible {
				modelID := p.Brief.VideoModel
				if p.Canvas != nil {
					modelID = p.Canvas.ModelID
				}
				if model, err := media.FindModel(p.Models, modelID, "video"); err == nil && model.IsTokonHappyWan() {
					continue
				}
			}
			if p.Canvas != nil {
				// 旧客户端会因一条纯音频任务拒绝整个概览，已声明新版画布契约的客户端可读取完整历史。
				canvas := p.Canvas
				if !bananaCompatible && !legacyBananaCanvas(p) {
					continue
				}
				if !audioOnlyCompatible && len(canvas.AudioAssetIDs) > 0 && len(canvas.AssetIDs)+len(canvas.VideoReferences) == 0 {
					continue
				}
				view := s.OverviewProjectView(&p, overview)
				view.CanPublishToTeam = mayPublish && p.UserID == a.User.ID
				view.PendingLocalDeliveryIDs = p.PendingLocalDeliveryIDs(a.User.ID, a.Device.ID, deliveryAssets)
				generations = append(generations, view)
			} else {
				projects = append(projects, s.OverviewProjectView(&p, overview))
			}
		}
		quota, _ := credits.ParseCreditsToMicro(m.Team.QuotaCredits)
		used, _ := credits.ParseCreditsToMicro(m.Team.UsedCredits)
		// 余额只由已结算账本决定；进行中的聊天和媒体不占用点数，负余额如实返回。
		pricing, e := s.Repo.ReferencePricing(c.Request.Context())
		if e != nil {
			c.JSON(503, fail(503, "reference_pricing_unavailable"))
			return
		}
		templates, testTemplates, e := s.VideoTemplateCatalog(ctx, models)
		if e != nil {
			c.JSON(503, fail(503, "video_templates_unavailable"))
			return
		}
		publicMediaData(c, deps, gin.H{"user": gin.H{"id": a.User.ID, "name": a.User.DisplayName}, "team": gin.H{"id": m.Team.ID, "name": m.Team.Name, "availableMicro": quota - used, "reservedMicro": int64(0), "unlimited": m.Team.Unlimited}, "models": publicVideoModelsWithPortraits(c, s, m.Team.ID, models), "videoTemplates": templates, "videoTestTemplates": testTemplates, "assets": assets, "mediaLibrary": library, "projects": projects, "generations": generations, "compositionAvailable": media.CompositionAvailable(), "referencePricing": pricing, "capabilities": s.FinishingCapabilities(ctx), "mediaOrigin": s.Blobs.Origin})
	})
	router.POST("/api/v1/media/assets", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		videoLimit := int64(50 << 20)
		extended := c.GetHeader("X-Mendao-Canvas-Version") == "3"
		if extended {
			videoLimit = media.MaxTokonHappyWanVideoBytes
		}
		extendUploadReadDeadline(c)
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, videoLimit+64<<10)
		form, e := parseStreamedMultipart(c.Request, depsUploadSpoolRoot(deps), videoLimit, 64<<10)
		if e != nil {
			if isUploadTooLargeErr(e) {
				c.JSON(413, fail(413, fmt.Sprintf("视频最大 %d MB，图片最大 30 MB，音频最大 15 MB", videoLimit>>20)))
				return
			}
			c.JSON(400, fail(400, "缺少素材"))
			return
		}
		defer form.RemoveAll()
		uploaded := form.FirstFile("file")
		if uploaded == nil {
			c.JSON(400, fail(400, "缺少素材"))
			return
		}
		asset, e := s.UploadCanvasFileForUser(c.Request.Context(), m.Team.ID, uploaded.Filename, form.Value("product"), uploaded.upload, mediaAssetActor(a, m), extended)
		if e != nil {
			mediaError(c, deps, e)
			return
		}
		publicMediaData(c, deps, asset)
	})
	router.POST("/api/v1/media/projects", func(c *gin.Context) {
		a, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body struct {
			ID    string      `json:"id"`
			Brief media.Brief `json:"brief"`
		}
		if !mediaBody(c, &body) {
			return
		}
		if !body.Brief.SourceOnly && !media.CompositionAvailable() {
			c.JSON(503, fail(503, "composition_dependencies_missing"))
			return
		}
		p, e := s.Create(c.Request.Context(), m.Team.ID, a.User.ID, a.Device.ID, body.ID, body.Brief)
		if e != nil {
			mediaError(c, deps, e)
			return
		}
		publicMediaData(c, deps, s.ProjectView(c.Request.Context(), p))
	})
	router.GET("/api/v1/media/projects/:id", func(c *gin.Context) {
		_, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		p, e := s.Repo.Get(c.Request.Context(), m.Team.ID, c.Param("id"))
		if e != nil {
			internalError(c, deps, e)
			return
		}
		if p == nil || p.Agent != nil {
			c.Status(404)
			return
		}
		publicMediaData(c, deps, s.ProjectView(c.Request.Context(), p))
	})
	router.POST("/api/v1/media/projects/:id/:action", func(c *gin.Context) {
		auth, m, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		if c.Param("action") == "recompose" {
			var body mediaRecomposeRequest
			if !mediaBody(c, &body) {
				return
			}
			p, e := s.Recompose(c.Request.Context(), m.Team.ID, auth.User.ID, c.Param("id"), body.Version, body.RequestID, body.Edit)
			if e != nil {
				mediaError(c, deps, e)
				return
			}
			publicMediaData(c, deps, s.ProjectView(c.Request.Context(), p))
			return
		}
		var body struct {
			Version           int64                    `json:"version"`
			Analysis          media.Analysis           `json:"analysis"`
			InputID           string                   `json:"inputId"`
			Error             string                   `json:"error"`
			Plan              media.Plan               `json:"plan"`
			Brief             media.Brief              `json:"brief"`
			SourceAnalysis    media.SourceAnalysis     `json:"sourceAnalysis"`
			ImageAnalysis     media.ImageAnalysis      `json:"imageAnalysis"`
			PlanningResult    media.PlanningResult     `json:"planningResult"`
			TemplateSelection *media.TemplateSelection `json:"templateSelection"`
			CreativeDirection *string                  `json:"creativeDirection"`
			RetrySettings     *media.RetrySettings     `json:"retrySettings"`
		}
		if !mediaBody(c, &body) {
			return
		}
		if body.RetrySettings != nil && c.Param("action") != "retry" {
			mediaError(c, deps, media.ErrInvalid)
			return
		}
		if (body.TemplateSelection != nil || body.CreativeDirection != nil) && c.Param("action") != "analysis" {
			mediaError(c, deps, media.ErrInvalid)
			return
		}
		if body.Version <= 0 {
			c.JSON(400, fail(400, "缺少制作单版本"))
			return
		}
		current, err := s.Repo.Get(c.Request.Context(), m.Team.ID, c.Param("id"))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if current != nil && current.Agent != nil {
			c.Status(http.StatusNotFound)
			return
		}
		if current != nil && (current.SourceChecksum != "" || current.Brief.TemplateAutoGenerate) && (current.UserID != auth.User.ID || current.DeviceID != auth.Device.ID) {
			c.JSON(403, fail(403, "video_analysis_scope_invalid"))
			return
		}
		var p *media.Project
		var e error
		switch c.Param("action") {
		case "retry":
			if body.RetrySettings != nil {
				p, e = s.RetryWithModel(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, *body.RetrySettings)
			} else {
				p, e = s.Action(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, "retry")
			}
		case "analysis":
			p, e = s.BindWithDirection(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.Analysis, body.TemplateSelection, body.CreativeDirection)
		case "plan":
			p, e = s.SetPlan(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.InputID, body.Plan)
		case "source-analysis":
			p, e = s.SetSourceAnalysis(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.InputID, body.SourceAnalysis)
		case "image-analysis":
			p, e = s.SetImageAnalysis(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.InputID, body.ImageAnalysis)
		case "planning-result":
			p, e = s.SetPlanningResult(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.InputID, body.PlanningResult)
		case "configure":
			p, e = s.ConfigureReference(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.Brief)
		case "revise":
			p, e = s.Revise(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.Plan)
		case "analysis-failed":
			if body.InputID == "" && body.Error == "" {
				p, e = s.Action(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, "analysis-failed")
			} else {
				p, e = s.FailAnalysis(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, body.InputID, body.Error)
			}
		default:
			if c.Param("action") == "generate" && !media.CompositionAvailable() {
				c.JSON(503, fail(503, "composition_dependencies_missing"))
				return
			}
			p, e = s.Action(c.Request.Context(), m.Team.ID, c.Param("id"), body.Version, c.Param("action"))
		}
		if e != nil {
			mediaError(c, deps, e)
			return
		}
		publicMediaData(c, deps, s.ProjectView(c.Request.Context(), p))
	})
	router.GET("/console/api/media/models", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		models, raw, e := s.Repo.ModelCatalog(c.Request.Context())
		if e != nil {
			internalError(c, deps, e)
			return
		}
		setMediaCatalogHeaders(c, raw)
		c.JSON(200, okData(consoleMediaModels(models)))
	})
	router.PUT("/console/api/media/models", func(c *gin.Context) {
		actor, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		var models []media.Model
		if !mediaBody(c, &models) {
			return
		}
		if models == nil {
			c.JSON(400, fail(400, "媒体目录应为模型数组"))
			return
		}
		match := c.GetHeader("If-Match")
		if match == "" {
			c.JSON(428, fail(428, "请刷新媒体目录后再保存"))
			return
		}
		raw, e := deps.Store.GetConfigValue(c.Request.Context(), media.ConfigKey)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		if match != mediaCatalogETag(raw) {
			c.JSON(409, fail(409, "媒体目录已更新，请核对最新配置"))
			return
		}
		if e := media.ValidateModels(models); e != nil {
			mediaError(c, deps, e)
			return
		}
		// 预先批量加载全部供应商，消除媒体目录校验中的嵌套 GetUpstreamProvider N+1。
		providersByID, e := loadProvidersByID(c.Request.Context(), deps)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		// 目录配置允许绑定尚未启用/尚未填密钥的供应商，便于先建模型再补密钥；
		// 真正提交生成时 s.Provider 仍会拒绝不可用供应商。
		for _, m := range models {
			providerIDs := []string{m.ProviderID}
			for _, route := range m.Routes {
				providerIDs = append(providerIDs, route.ProviderID)
			}
			for _, providerID := range providerIDs {
				prov, exists := providersByID[providerID]
				if !exists {
					c.JSON(400, fail(400, "媒体模型绑定的上游供应商不存在"))
					return
				}
				p := &prov
				if m.RequiresTokonSeedance() && !upstreamurl.IsTokonBase(p.BaseURL) {
					c.JSON(400, fail(400, "该 Seedance 型号需要绑定 Tokon 渠道"))
					return
				}
				if !media.TokonSeedreamProviderMatches(m, p) {
					c.JSON(400, fail(400, "Tokon Seedream 需要显式配置中转并绑定对应分组的渠道"))
					return
				}
				if !media.TokonHappyWanProviderMatches(m, p) {
					c.JSON(400, fail(400, "Tokon HappyWan 需要绑定对应折扣分组的渠道"))
					return
				}
			}
		}
		data, e := json.Marshal(models)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		changed, e := deps.Store.CompareAndSwapConfigValue(c.Request.Context(), media.ConfigKey, raw, data)
		if e != nil {
			internalError(c, deps, e)
			return
		}
		if !changed {
			c.JSON(409, fail(409, "媒体目录已更新，请核对最新配置"))
			return
		}
		writeAudit(c.Request.Context(), deps, actor, "media.models.update", "media_catalog", media.ConfigKey, gin.H{"modelCount": len(models)})
		// 媒体目录也决定视频模板的可用型号，通知客户端重新读取媒体概览。
		deps.ConfigEvents.Emit(events.DomainTemplateLibrary)
		setMediaCatalogHeaders(c, data)
		c.JSON(200, okData(consoleMediaModels(models)))
	})
	router.GET("/console/api/media/projects", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		all, e := s.Repo.All(c.Request.Context())
		if e != nil {
			internalError(c, deps, e)
			return
		}
		pending := []media.Project{}
		for _, p := range all {
			if p.Status == "reconciliation_required" || p.HasPendingVideoUsage() || media.NarrationNeedsReconciliation(p) {
				pending = append(pending, p)
			}
		}
		c.JSON(200, okData(pending))
	})
	router.POST("/console/api/media/projects/:team/:id/reconcile", func(c *gin.Context) {
		actor, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		var body media.Reconciliation
		if !mediaBody(c, &body) {
			return
		}
		p, e := s.Reconcile(c.Request.Context(), c.Param("team"), c.Param("id"), body)
		if e != nil {
			mediaError(c, deps, e)
			return
		}
		writeAudit(c.Request.Context(), deps, actor, "media.project.reconcile", "media_project", p.ID, gin.H{"teamId": p.TeamID, "shot": body.Shot, "outcome": body.Outcome, "reason": body.Reason})
		c.JSON(200, okData(p))
	})
}

const mediaCatalogVersionHeader = "X-Media-Catalog-Version"

func setMediaCatalogHeaders(c *gin.Context, raw []byte) {
	version := mediaCatalogETag(raw)
	// 代理压缩会把强 ETag 改为弱标签，目录写入版本须独立透传，才能按原快照做条件更新。
	c.Header(mediaCatalogVersionHeader, version)
	c.Header("ETag", version)
	c.Header("Cache-Control", "no-store")
}

func mediaCatalogETag(raw []byte) string {
	return `"media-models-` + displayVersion(json.RawMessage(raw)) + `"`
}

func mediaBody(c *gin.Context, out any) bool {
	return decodeMediaBody(c, out, "视频参数不合法") && resolveMediaBodyAliases(c, out)
}

func decodeMediaBody(c *gin.Context, out any, message string) bool {
	limit := int64(256 << 10)
	if c.Param("action") == "planning-result" {
		limit = 1 << 20
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil {
		c.JSON(400, fail(400, message))
		return false
	}
	if d.Decode(new(any)) != io.EOF {
		c.JSON(400, fail(400, message))
		return false
	}
	return true
}

func publicMediaModels(models []media.Model) []gin.H {
	out := make([]gin.H, 0, len(models))
	groupNames := map[string]string{}
	for _, m := range models {
		m = media.NormalizeSeedanceDuration(m)
		id, name := publicMediaModelGroupID(m), publicMediaModelGroupName(m)
		// 名称不是身份；历史条目名称不一致时按稳定顺序选取一个公开组名。
		if previous, exists := groupNames[id]; !exists || name < previous {
			groupNames[id] = name
		}
	}
	for _, m := range models {
		m = media.NormalizeSeedanceDuration(m)
		resolutions := append([]string{}, m.Resolutions...)
		if m.Kind == "image" {
			resolutions = media.ImageResolutions(m)
		}
		durations := append([]int{}, m.Durations...)
		// 区间目录向旧客户端展开为枚举，避免它们拿到空 durations 而无法提交；
		// 新客户端优先读取 minDuration/maxDuration。
		if m.MinDuration > 0 && m.MaxDuration >= m.MinDuration {
			durations = m.AllowedDurations()
		}
		canvasCapability := media.CanvasCapabilitiesFor(m)
		// 用户消耗用于客户端展示；供应商成本与内部价格版本只用于服务端计费及 root 控制台。
		name := groupNames[publicMediaModelGroupID(m)]
		model := gin.H{"id": m.ID, "name": name, "kind": m.Kind, "resolutions": resolutions, "maxReferenceImages": media.MaxReferenceImages(m), "durations": durations, "generateAudio": m.GenerateAudio, "priceMicro": m.PriceMicro}
		// 客户端旧版计费单位枚举只描述视频，图片保留按张的缺省口径。
		if m.Kind != "image" && m.BillingUnit != "" {
			model["billingUnit"] = m.BillingUnit
		}
		if m.TokenPriceMicroPerMillion > 0 {
			model["tokenPriceMicroPerMillion"] = m.TokenPriceMicroPerMillion
		}
		if task := m.NanoBananaTask(); task != "" {
			model["nanoBananaTask"] = task
		}
		if capability := media.ImageCapabilitiesFor(m); capability != nil {
			model["imageCapabilities"] = capability
		}
		if pricing := media.PublicImagePricing(m); pricing != nil {
			tiers := make([]gin.H, 0, len(pricing.OutputTiers))
			for _, tier := range pricing.OutputTiers {
				tiers = append(tiers, gin.H{"maxPixels": tier.MaxPixels, "priceMicro": tier.PriceMicro})
			}
			model["imagePricing"] = gin.H{"inputPriceMicro": pricing.InputPriceMicro, "outputTiers": tiers}
		}
		if len(m.RequestPriceTiers) > 0 {
			// 只公开用户售价；分档成本留在 root 控制台与用量快照。
			tiers := make([]gin.H, 0, len(m.RequestPriceTiers))
			for _, tier := range m.RequestPriceTiers {
				tiers = append(tiers, gin.H{"minDuration": tier.MinDuration, "maxDuration": tier.MaxDuration, "priceMicro": tier.PriceMicro})
			}
			model["requestPriceTiers"] = tiers
		}
		groupID := publicMediaModelGroupID(m)
		model["groupId"] = groupID
		model["groupName"] = groupNames[groupID]
		model["aspectRatios"] = media.ModelAspectRatios(m)
		if canvasCapability != nil {
			model["canvasCapabilities"] = canvasCapability
		}
		if m.MinDuration > 0 && m.MaxDuration >= m.MinDuration {
			model["minDuration"] = m.MinDuration
			model["maxDuration"] = m.MaxDuration
		}
		if m.VideoReference != nil {
			reference := gin.H{
				"maxDurationSeconds": m.VideoReference.MaxDurationSeconds,
				"maxImages":          m.VideoReference.MaxImages,
				"priceMicro":         m.VideoReference.PriceMicro,
			}
			if m.VideoReference.InputSecondPricing {
				reference["inputSecondPricing"] = true
			}
			// 可选能力仅在配置后下发，保持旧目录缺字段的wire语义。
			if m.VideoReference.MaxAudioSeconds > 0 {
				reference["maxAudioSeconds"] = m.VideoReference.MaxAudioSeconds
			}
			if m.VideoReference.MaxSegments > 0 {
				reference["maxSegments"] = m.VideoReference.MaxSegments
			}
			// 旧目录没有 token 费率时不下发零值，保持 wire 兼容。
			if m.VideoReference.TokenPriceMicroPerMillion > 0 {
				reference["tokenPriceMicroPerMillion"] = m.VideoReference.TokenPriceMicroPerMillion
			}
			model["videoReference"] = reference
		}
		out = append(out, model)
	}
	return out
}

var legacyBananaRatios = []string{"1:1", "auto", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}

func legacyBananaCanvas(p media.Project) bool {
	c := p.Canvas
	m, err := media.FindModel(p.Models, c.ModelID, "image")
	if err != nil || m.NanoBananaTask() == "" {
		return true
	}
	return m.ImageTask == "" && c.ImageOptions == nil && len(c.AssetIDs) <= 10 && slices.Contains(legacyBananaRatios, c.AspectRatio)
}
