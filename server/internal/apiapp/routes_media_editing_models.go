package apiapp

import (
	"context"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func editingLevel(level string) bool {
	return level == "low" || level == "medium" || level == "high"
}

type editingModel struct {
	item  contracts.VideoEditingModel
	model userConfigModel
}

// 目录和实际下发使用同一套团队权限、模型配置及协议检查。每次请求都重新读取，防止复用旧目录授权。
func editingModels(ctx context.Context, deps *Deps, teamID, selectedID string) ([]editingModel, error) {
	policy, err := deps.Store.GetTeamPolicy(ctx, teamID)
	if err != nil {
		return nil, err
	}
	models, err := deps.Store.ListModels(ctx, false)
	if err != nil {
		return nil, err
	}
	var allowed []store.PlatformModelRecord
	for _, model := range models {
		if model.Enabled && store.TeamModelAllowed(policy, model.ModelID) && (selectedID == "" || model.ModelID == selectedID) {
			allowed = append(allowed, model)
		}
	}
	return evaluateEditingModels(ctx, deps, allowed)
}

func evaluateEditingModels(ctx context.Context, deps *Deps, allowed []store.PlatformModelRecord) ([]editingModel, error) {
	if len(allowed) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(allowed))
	for _, model := range allowed {
		ids = append(ids, model.ModelID)
	}
	batch, err := loadAnalysisBatchContext(ctx, deps, ids)
	if err != nil {
		return nil, err
	}
	result := make([]editingModel, 0, len(allowed))
	for _, model := range allowed {
		provisioned := userConfigModel{
			ModelID: model.ModelID, DisplayName: model.DisplayName, Protocol: batch.protocols[model.ModelID], ConfigMode: model.ConfigMode, Config: model.ModelConfig,
		}
		// 信封可为模型指定不同于网关默认值的协议，目录要按客户端实际收到的协议匹配能力规则。
		apiType := effectiveModelProtocol(provisioned, deps.Env.GatewayAPIType)
		cfg, err := effectiveAnalysisModelCapabilitiesCompiled(deps, batch.compiled, model, apiType)
		if err != nil {
			return nil, err
		}
		item := contracts.VideoEditingModel{ID: model.ModelID, Name: strings.TrimSpace(model.DisplayName)}
		item.ReasoningLevels = []string{}
		if item.Name == "" {
			item.Name = model.ModelID
		}
		// 智能后期只读取本机测量的文字摘要，不应套用原片分析所要求的视觉输入和 high 档位。
		if !textCapabilitiesValid(cfg) || normalizeReasoningLevel(cfg.OptionSpecs.ReasoningLevel) != nil {
			item.UnavailableReason = "model_config_invalid"
		} else {
			if reasoning := cfg.OptionSpecs.ReasoningLevel; reasoning != nil {
				for _, level := range reasoning.Values {
					if editingLevel(level) {
						item.ReasoningLevels = append(item.ReasoningLevels, level)
					}
				}
			}
			if !cfg.Properties.SupportsToolCall {
				item.UnavailableReason = "tool_call_required"
			} else {
				item.UnavailableReason = batch.upstreamUnavailableReason(deps, model)
			}
		}
		item.Available = item.UnavailableReason == ""
		result = append(result, editingModel{item: item, model: provisioned})
	}
	return result, nil
}

func registerEditingModelRoutes(router *gin.Engine, deps *Deps) {
	router.GET("/api/v1/media/editing-models", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		_, membership, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		models, err := editingModels(c.Request.Context(), deps, membership.Team.ID, "")
		if err != nil {
			internalError(c, deps, err)
			return
		}
		catalog := contracts.VideoEditingModelCatalog{Models: make([]contracts.VideoEditingModel, 0, len(models))}
		for _, model := range models {
			catalog.Models = append(catalog.Models, model.item)
			if model.item.Available && catalog.DefaultModelID == "" {
				catalog.DefaultModelID = model.item.ID
			}
		}
		c.JSON(200, okData(catalog))
	})

	router.GET("/api/v1/media/editing-model", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		auth, membership, ok := mediaIdentity(c, deps)
		if !ok {
			return
		}
		versions, _ := c.GetQueryArray(contracts.ProvisioningVersionQuery)
		version, ok := contracts.ParseProvisioningVersion(versions)
		if !ok || version != 3 {
			c.JSON(400, fail(400, "provisioning_version_unsupported"))
			return
		}
		ids, _ := c.GetQueryArray("modelId")
		if len(ids) != 1 || strings.TrimSpace(ids[0]) == "" || len(ids[0]) > 256 {
			c.JSON(400, fail(400, "editing_model_required"))
			return
		}
		level := ""
		if levels, provided := c.GetQueryArray("thoughtLevel"); provided {
			if len(levels) != 1 || !editingLevel(levels[0]) {
				c.JSON(400, fail(400, "editing_thought_level_invalid"))
				return
			}
			level = levels[0]
		}
		models, err := editingModels(c.Request.Context(), deps, membership.Team.ID, ids[0])
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if len(models) != 1 || !models[0].item.Available || (level != "" && !slices.Contains(models[0].item.ReasoningLevels, level)) {
			c.JSON(503, fail(503, "platform_editing_model_unavailable"))
			return
		}
		model := models[0].model
		model.Config = canonicalModelConfig(model.Config)
		envelope := buildUserConfigEnvelope(BuildUserConfigInput{
			UserID: auth.User.ID, TeamID: membership.Team.ID, DeviceTokenID: auth.Device.ID,
			GatewayAPI: gatewayAPI{Type: deps.Env.GatewayAPIType, BaseURL: deps.Env.GatewayAPIBaseURL},
			Models:     []userConfigModel{model}, DefaultModelID: model.ModelID,
			ProviderName: "Mendao Video Editing", ProvisioningVersion: version,
		})
		if level != "" {
			selection := envelope["personalConfig"].(map[string]any)["defaultModelSelection"].(map[string]any)
			selection["options"] = map[string]any{"reasoningLevel": level}
		}
		c.JSON(200, okData(gin.H{"envelope": withPlatformAccessToken(envelope, auth.resolvePlaintextToken(deps))}))
	})
}
