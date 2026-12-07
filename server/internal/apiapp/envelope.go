package apiapp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"sort"
	"strings"
)

// user-config-builder.ts 的镜像:构造与客户端 Provider Provisioning 信封同构的载荷。
// 客户端按同一 schema 校验后写入 personal 层;出站前必须保持字段集合与语义完全一致。

const (
	platformProviderID         = "platform:gateway"
	platformProviderName       = "Mendao Platform"
	legacyUserConfigProjection = 2
)

type gatewayAPI struct {
	Type    string `json:"type"`
	BaseURL string `json:"baseUrl"`
}

type userConfigModel struct {
	ModelID     string
	DisplayName string
	// Protocol 是该模型当前可用上游协议；空值回退到信封的默认协议。
	Protocol store.UpstreamProtocol
	// ConfigMode = recommended 时不带能力 override，让客户端使用当前内置官方规则。
	ConfigMode string
	Config     []byte
}

type BuildUserConfigInput struct {
	UserID              string
	TeamID              string
	DeviceTokenID       string
	GatewayAPI          gatewayAPI
	Models              []userConfigModel
	DefaultModelID      string
	ProviderName        string
	ProvisioningVersion int
}

func effectiveModelProtocol(model userConfigModel, defaultProtocol string) string {
	if protocol := strings.TrimSpace(string(model.Protocol)); protocol != "" {
		return protocol
	}
	if protocol := strings.TrimSpace(defaultProtocol); protocol != "" {
		return protocol
	}
	return string(store.ProtocolOpenAIChatCompletions)
}

// buildUserConfigEnvelope 输出可直接 JSON 化的 map。平台始终只下发一个托管 Provider，
// 各模型真实上游协议由精确模型规则表达，避免不同协议 Provider 身份分裂平台目录。
func buildUserConfigEnvelope(input BuildUserConfigInput) map[string]any {
	modelIDs := make([]string, 0, len(input.Models))
	for _, model := range input.Models {
		modelIDs = append(modelIDs, model.ModelID)
	}
	providerName := input.ProviderName
	if providerName == "" {
		providerName = platformProviderName
	}
	providerRule := map[string]any{
		"providerId":   platformProviderID,
		"providerName": providerName,
		"enabled":      len(input.Models) > 0,
		"config": map[string]any{
			"group":            "standard-personal",
			"access":           map[string]any{"type": "api-key"},
			"api":              map[string]any{"type": input.GatewayAPI.Type, "baseUrl": input.GatewayAPI.BaseURL},
			"personalModelIds": modelIDs,
			"modelOrder":       modelIDs,
			"visibility":       "visible",
		},
	}
	providerModelRules := make([]any, 0, len(input.Models))
	for _, model := range input.Models {
		ruleConfig := map[string]any{"enabled": true}
		if displayName := store.ModelDisplayName(model.ModelID, model.DisplayName); displayName != "" {
			ruleConfig["displayName"] = displayName
		}
		if model.ConfigMode == modelConfigManual && len(model.Config) > 0 {
			var override map[string]any
			if json.Unmarshal(model.Config, &override) == nil {
				for _, key := range []string{"properties", "optionSpecs"} {
					if value, exists := override[key]; exists {
						ruleConfig[key] = value
					}
				}
			}
		}
		providerModelRules = append(providerModelRules, map[string]any{
			"providerId": platformProviderID,
			"modelId":    model.ModelID,
			"apiType":    effectiveModelProtocol(model, input.GatewayAPI.Type),
			"config":     ruleConfig,
		})
	}
	personalConfig := map[string]any{
		"providerConfigRules": map[string]any{"providerRules": []any{providerRule}},
		"modelConfigRules": map[string]any{
			"providerModelRules":       providerModelRules,
			"manualProviderModelRules": []any{},
		},
		"providerOrder": []any{platformProviderID},
	}
	if input.DefaultModelID != "" {
		personalConfig["defaultModelSelection"] = map[string]any{
			"providerId": platformProviderID,
			"modelId":    input.DefaultModelID,
		}
	}
	envelope := map[string]any{
		"schemaVersion":  input.ProvisioningVersion,
		"syncId":         computeUserConfigSyncID(input),
		"personalConfig": personalConfig,
		"credentials":    []any{},
	}
	// 已发布客户端严格校验 v1/v2 和 accountSettings，只有明确请求 v3 才发送精简信封。
	if input.ProvisioningVersion != 3 {
		envelope["schemaVersion"] = 1
		envelope["accountSettings"] = map[string]any{
			"providerFamilyDomain":               nil,
			"providerFamilyConnectionSelections": map[string]any{},
		}
	}
	return envelope
}

// withPlatformAccessToken:把设备 token 写入网关 Provider 的 config.access.apiKey
// (客户端 Registry 只认这里;credentials 通道普通 personal provider 不消费)。
func isPlatformGatewayProviderID(value any) bool {
	providerID, ok := value.(string)
	return ok && providerID == platformProviderID
}

func withPlatformAccessToken(envelope map[string]any, deviceToken string) map[string]any {
	personal, _ := envelope["personalConfig"].(map[string]any)
	providerRulesHolder, _ := personal["providerConfigRules"].(map[string]any)
	rules, _ := providerRulesHolder["providerRules"].([]any)
	updated := make([]any, 0, len(rules))
	for _, rule := range rules {
		typed, ok := rule.(map[string]any)
		if !ok || !isPlatformGatewayProviderID(typed["providerId"]) {
			updated = append(updated, rule)
			continue
		}
		config, ok := typed["config"].(map[string]any)
		if !ok {
			updated = append(updated, rule)
			continue
		}
		access, ok := config["access"].(map[string]any)
		if !ok {
			updated = append(updated, rule)
			continue
		}
		newAccess := make(map[string]any, len(access)+1)
		for key, value := range access {
			newAccess[key] = value
		}
		newAccess["apiKey"] = deviceToken
		newConfig := make(map[string]any, len(config))
		for key, value := range config {
			newConfig[key] = value
		}
		newConfig["access"] = newAccess
		newRule := make(map[string]any, len(typed))
		for key, value := range typed {
			newRule[key] = value
		}
		newRule["config"] = newConfig
		updated = append(updated, newRule)
	}
	providerRulesHolder["providerRules"] = updated
	return envelope
}

// computeUserConfigSyncID:内容寻址的 syncId(同设备+同配置 → 同值,客户端据此跳过重复应用)。
// 稳定序列化口径与 TS 一致:字段固定顺序、models 按 id 排序(大小写无关近似 localeCompare)。
func computeUserConfigSyncID(input BuildUserConfigInput) string {
	type modelStable struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName,omitempty"`
		Protocol    string `json:"protocol,omitempty"`
		ConfigMode  string `json:"configMode"`
		Config      string `json:"config,omitempty"`
	}
	models := make([]modelStable, 0, len(input.Models))
	for _, model := range input.Models {
		mode := model.ConfigMode
		if mode == "" {
			mode = modelConfigRecommended
		}
		config := ""
		if mode == modelConfigManual && len(model.Config) > 0 {
			config = string(model.Config)
		}
		models = append(models, modelStable{
			ID:          model.ModelID,
			DisplayName: store.ModelDisplayName(model.ModelID, model.DisplayName),
			Protocol:    effectiveModelProtocol(model, input.GatewayAPI.Type),
			ConfigMode:  mode, Config: config,
		})

	}
	sort.SliceStable(models, func(i, j int) bool {
		li, lj := strings.ToLower(models[i].ID), strings.ToLower(models[j].ID)
		if li != lj {
			return li < lj
		}
		return models[i].ID < models[j].ID
	})
	stable := struct {
		UserID         string        `json:"userId"`
		TeamID         *string       `json:"teamId"`
		DeviceTokenID  string        `json:"deviceTokenId"`
		GatewayAPI     gatewayAPI    `json:"gatewayApi"`
		DefaultModelID *string       `json:"defaultModelId"`
		Models         []modelStable `json:"models"`
	}{
		UserID:        input.UserID,
		DeviceTokenID: input.DeviceTokenID,
		GatewayAPI:    input.GatewayAPI,
		Models:        models,
	}
	if input.TeamID != "" {
		teamID := input.TeamID
		stable.TeamID = &teamID
	}
	if input.DefaultModelID != "" {
		defaultID := input.DefaultModelID
		stable.DefaultModelID = &defaultID
	}
	raw, err := jsonMarshalNoHTML(stable)
	if err != nil {
		return "ucfg_invalid"
	}
	sum := sha256.Sum256(raw)
	projectionVersion := legacyUserConfigProjection
	if input.ProvisioningVersion == 3 {
		projectionVersion = 3
	}
	return fmt.Sprintf("ucfg_v%d_%s", projectionVersion, hex.EncodeToString(sum[:])[:40])
}
