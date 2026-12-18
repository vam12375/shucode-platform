package apiapp

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

// analysisBatchContext 一次性加载分析模型评估所需的全部只读元数据，消除循环内 N×(Release+Routes+Providers+Protocols) N+1。
type analysisBatchContext struct {
	compiled      *compiledReleaseCapabilities
	routesByModel map[string][]store.UpstreamRouteRecord
	providersByID map[string]store.UpstreamProviderRecord
	providerAvail map[string]bool
	protocols     map[string]store.UpstreamProtocol
}

func loadAnalysisBatchContext(ctx context.Context, deps *Deps, modelIDs []string) (*analysisBatchContext, error) {
	active, err := deps.Store.GetActiveRelease(ctx)
	if err != nil {
		return nil, err
	}
	compiled, err := loadCompiledReleaseCapabilities(active)
	if err != nil {
		return nil, err
	}
	routes, err := deps.Store.ListUpstreamRoutes(ctx, "", true)
	if err != nil {
		return nil, err
	}
	providers, err := deps.Store.ListUpstreamProviders(ctx, true)
	if err != nil {
		return nil, err
	}
	protocols, err := gatewayModelProtocols(ctx, deps, modelIDs)
	if err != nil {
		return nil, err
	}
	routesByModel := make(map[string][]store.UpstreamRouteRecord)
	for _, r := range routes {
		routesByModel[r.ModelID] = append(routesByModel[r.ModelID], r)
	}
	providersByID := make(map[string]store.UpstreamProviderRecord, len(providers))
	for _, p := range providers {
		providersByID[p.ID] = p
	}
	return &analysisBatchContext{
		compiled:      compiled,
		routesByModel: routesByModel,
		providersByID: providersByID,
		providerAvail: make(map[string]bool, len(providers)),
		protocols:     protocols,
	}, nil
}

func (b *analysisBatchContext) isProviderAvailable(deps *Deps, providerID string) bool {
	if avail, checked := b.providerAvail[providerID]; checked {
		return avail
	}
	p, ok := b.providersByID[providerID]
	avail := ok && analysisProviderAvailable(deps, &p)
	b.providerAvail[providerID] = avail
	return avail
}

func (b *analysisBatchContext) unavailableReason(deps *Deps, model store.PlatformModelRecord, vision bool) (string, error) {
	config, err := effectiveAnalysisModelCapabilitiesCompiled(deps, b.compiled, model, deps.Env.GatewayAPIType)
	if err != nil {
		return "", err
	}
	if reason := analysisCapabilitiesReason(config, vision); reason != "" {
		return reason, nil
	}
	return b.upstreamUnavailableReason(deps, model), nil
}

func (b *analysisBatchContext) upstreamUnavailableReason(deps *Deps, model store.PlatformModelRecord) string {
	routes := b.routesByModel[model.ModelID]
	available := false
	for _, route := range routes {
		if !route.Enabled {
			continue
		}
		if b.isProviderAvailable(deps, route.ProviderID) {
			available = true
			break
		}
	}
	if len(routes) == 0 && model.UpstreamProviderID != "" {
		available = b.isProviderAvailable(deps, model.UpstreamProviderID)
	}
	if _, protocolAvailable := b.protocols[model.ModelID]; !available || !protocolAvailable {
		return "upstream_unavailable"
	}
	return ""
}

func textCapabilitiesValid(config *modelCapabilityConfig) bool {
	return config != nil && config.Properties.ContextWindow > 0 && config.OptionSpecs.MaxOutputTokens.Max > 0 && config.Properties.InputFormat.SupportsText && config.Properties.OutputFormat.SupportsText
}

func analysisCapabilitiesReason(config *modelCapabilityConfig, vision bool) string {
	if !textCapabilitiesValid(config) {
		return "model_config_invalid"
	}
	if vision && !config.Properties.InputFormat.SupportsImage {
		return "vision_required"
	}
	reasoning := config.OptionSpecs.ReasoningLevel
	high := false
	if reasoning != nil && strings.TrimSpace(reasoning.Map) != "" {
		for _, value := range reasoning.Values {
			if value == "high" {
				high = true
				break
			}
		}
	}
	if !high {
		return "high_reasoning_required"
	}
	return ""
}

func registerMediaSourceRoutes(router *gin.Engine, deps *Deps) {
	registerEditingModelRoutes(router, deps)
	router.POST("/api/v1/media/reference-analyses", func(c *gin.Context) {
		auth, membership, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		var body struct {
			ID      string `json:"id"`
			AssetID string `json:"assetId"`
		}
		if !mediaBody(c, &body) {
			return
		}
		p, err := deps.Media.CreateReferenceAnalysis(c.Request.Context(), membership.Team.ID, auth.User.ID, auth.Device.ID, body.ID, body.AssetID)
		if err != nil {
			mediaError(c, deps, err)
			return
		}
		publicMediaData(c, deps, p.View())
	})
	router.GET("/api/v1/media/analysis-models", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		_, membership, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		policy, err := deps.Store.GetTeamPolicy(ctx, membership.Team.ID)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		models, err := deps.Store.ListModels(ctx, false)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		allowedModels := make([]store.PlatformModelRecord, 0, len(models))
		allowedIDs := make([]string, 0, len(models))
		for _, model := range models {
			if model.Enabled && store.TeamModelAllowed(policy, model.ModelID) {
				allowedModels = append(allowedModels, model)
				allowedIDs = append(allowedIDs, model.ModelID)
			}
		}
		batch, err := loadAnalysisBatchContext(ctx, deps, allowedIDs)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		result := make([]contracts.VideoAnalysisModel, 0, len(allowedModels))
		defaultID := ""
		for _, model := range allowedModels {
			reason, err := batch.unavailableReason(deps, model, true)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			name := strings.TrimSpace(model.DisplayName)
			if name == "" {
				name = model.ModelID
			}
			item := contracts.VideoAnalysisModel{ID: model.ModelID, Name: name, Available: reason == "", UnavailableReason: reason}
			if reason == "" && defaultID == "" {
				defaultID = model.ModelID
			}
			result = append(result, item)
		}
		data := contracts.VideoAnalysisModelCatalog{Models: result, DefaultModelID: defaultID}
		c.JSON(200, okData(data))
	})
	router.GET("/api/v1/media/analysis-model", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		auth, membership, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		rawVision := c.Query("vision")
		version, ok := requestedProvisioningVersion(c)
		if !ok {
			return
		}
		if rawVision != "0" && rawVision != "1" {
			c.JSON(400, fail(400, "analysis_vision_required"))
			return
		}
		selectedID := strings.TrimSpace(c.Query("modelId"))
		if len(selectedID) > 256 {
			c.JSON(400, fail(400, "analysis_model_required"))
			return
		}
		ctx := c.Request.Context()
		policy, err := deps.Store.GetTeamPolicy(ctx, membership.Team.ID)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		models, err := deps.Store.ListModels(ctx, false)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		candidates := make([]store.PlatformModelRecord, 0, len(models))
		candidateIDs := make([]string, 0, len(models))
		for _, model := range models {
			if !model.Enabled || !store.TeamModelAllowed(policy, model.ModelID) || (selectedID != "" && selectedID != model.ModelID) {
				continue
			}
			candidates = append(candidates, model)
			candidateIDs = append(candidateIDs, model.ModelID)
		}
		if len(candidates) == 0 {
			c.JSON(503, fail(503, "platform_analysis_model_unavailable"))
			return
		}
		batch, err := loadAnalysisBatchContext(ctx, deps, candidateIDs)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		vision := rawVision == "1"
		for _, model := range candidates {
			reason, err := batch.unavailableReason(deps, model, vision)
			if err != nil {
				internalError(c, deps, err)
				return
			}
			if reason != "" {
				continue
			}
			protocol, available := batch.protocols[model.ModelID]
			if !available {
				continue
			}
			envelope := buildUserConfigEnvelope(BuildUserConfigInput{
				UserID: auth.User.ID, TeamID: membership.Team.ID, DeviceTokenID: auth.Device.ID,
				GatewayAPI:          gatewayAPI{Type: deps.Env.GatewayAPIType, BaseURL: deps.Env.GatewayAPIBaseURL},
				Models:              []userConfigModel{{ModelID: model.ModelID, DisplayName: model.DisplayName, Protocol: protocol, ConfigMode: model.ConfigMode, Config: canonicalModelConfig(model.ModelConfig)}},
				DefaultModelID:      model.ModelID,
				ProviderName:        "Mendao Video Analysis",
				ProvisioningVersion: version,
			})

			setSourceAnalysisReasoning(envelope)
			c.JSON(200, okData(gin.H{"envelope": withPlatformAccessToken(envelope, auth.resolvePlaintextToken(deps))}))
			return
		}
		c.JSON(503, fail(503, "platform_analysis_model_unavailable"))
	})
}

func analysisModelAvailable(ctx context.Context, deps *Deps, model store.PlatformModelRecord, vision bool) (bool, error) {
	reason, err := analysisModelUnavailableReason(ctx, deps, model, vision)
	return reason == "", err
}

func analysisModelUnavailableReason(ctx context.Context, deps *Deps, model store.PlatformModelRecord, vision bool) (string, error) {
	config, err := effectiveAnalysisModelCapabilities(ctx, deps, model)
	if err != nil {
		return "", err
	}
	if reason := analysisCapabilitiesReason(config, vision); reason != "" {
		return reason, nil
	}
	// 能力和真实连接决定资格，不能再按供应商品牌或上游型号名称筛选。
	routes, err := deps.Store.ListUpstreamRoutes(ctx, model.ModelID, true)
	if err != nil {
		return "", err
	}
	available := false
	if len(routes) > 0 {
		providers, err := loadProvidersByID(ctx, deps)
		if err != nil {
			return "", err
		}
		for _, route := range routes {
			if !route.Enabled {
				continue
			}
			if p, ok := providers[route.ProviderID]; ok && analysisProviderAvailable(deps, &p) {
				available = true
				break
			}
		}
	} else if model.UpstreamProviderID != "" {
		provider, err := deps.Store.GetUpstreamProvider(ctx, model.UpstreamProviderID)
		if err != nil {
			return "", err
		}
		available = analysisProviderAvailable(deps, provider)
	}
	if !available {
		return "upstream_unavailable", nil
	}
	_, protocolAvailable, err := gatewayProtocolForModel(ctx, deps, model)
	if err != nil {
		return "", err
	}
	if !protocolAvailable {
		return "upstream_unavailable", nil
	}
	return "", nil
}

func setSourceAnalysisReasoning(envelope map[string]any) {
	selection := envelope["personalConfig"].(map[string]any)["defaultModelSelection"].(map[string]any)
	selection["options"] = map[string]any{"reasoningLevel": "high"}
}

func analysisProviderAvailable(deps *Deps, provider *store.UpstreamProviderRecord) bool {
	if provider == nil || !provider.Enabled || strings.TrimSpace(provider.BaseURL) == "" || provider.APIKeyCiphertext == "" || deps.SecretBox == nil {
		return false
	}
	if provider.Protocol != store.ProtocolAnthropicMessages &&
		provider.Protocol != store.ProtocolOpenAIChatCompletions &&
		provider.Protocol != store.ProtocolOpenAIResponses {
		return false
	}
	key, err := deps.SecretBox.Decrypt(provider.APIKeyCiphertext)
	return err == nil && strings.TrimSpace(key) != ""
}
