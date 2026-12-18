package apiapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

// 客户端模型能力配置（与客户端 packages/shared/src/model-config.ts 同构）。
// recommended 模式不下发 override，由客户端当前内置 Release 的官方规则决定；
// manual 模式把这里的内容写进 providerModelRules[].config。
const (
	modelConfigRecommended = "recommended"
	modelConfigManual      = "manual"
)

type modelInputFormat struct {
	SupportsText  bool `json:"supportsText"`
	SupportsImage bool `json:"supportsImage"`
	SupportsVideo bool `json:"supportsVideo"`
	SupportsAudio bool `json:"supportsAudio"`
	SupportsPdf   bool `json:"supportsPdf"`
}

type modelOutputFormat struct {
	SupportsText bool `json:"supportsText"`
}

type modelConfigProperties struct {
	ContextWindow                 int64             `json:"contextWindow"`
	InputFormat                   modelInputFormat  `json:"inputFormat"`
	OutputFormat                  modelOutputFormat `json:"outputFormat"`
	SupportsToolCall              bool              `json:"supportsToolCall"`
	SupportsJsonSchemaOutput      bool              `json:"supportsJsonSchemaOutput"`
	SupportsNativeWebSearch       bool              `json:"supportsNativeWebSearch"`
	SupportsMidConversationSystem bool              `json:"supportsMidConversationSystem"`
	RequiresMfjsToolSchema        bool              `json:"requiresMfjsToolSchema"`
}

type modelMaxOutputTokens struct {
	Max int64 `json:"max"`
}

type modelOptionSpecs struct {
	MaxOutputTokens modelMaxOutputTokens `json:"maxOutputTokens"`
	ReasoningLevel  *modelReasoningLevel `json:"reasoningLevel,omitempty"`
}

type modelReasoningLevel struct {
	Values []string `json:"values"`
	Map    string   `json:"map"`
}

type modelCapabilityConfig struct {
	Properties  modelConfigProperties `json:"properties"`
	OptionSpecs modelOptionSpecs      `json:"optionSpecs"`
}

type modelCapabilityAnalysis struct {
	ModelID         string                `json:"modelId"`
	Config          modelCapabilityConfig `json:"config"`
	MatchedRules    int                   `json:"matchedRules"`
	Complete        bool                  `json:"complete"`
	ReleaseRevision *int64                `json:"releaseRevision"`
}

type releaseModelRule struct {
	ModelMatch   string         `json:"modelMatch"`
	APITypeMatch string         `json:"apiTypeMatch"`
	BaseURLMatch string         `json:"baseUrlMatch"`
	Config       map[string]any `json:"config"`
}

type releaseModelConfigRules struct {
	ModelRules        []releaseModelRule `json:"modelRules"`
	ModelAPIRules     []releaseModelRule `json:"modelApiRules"`
	ProviderSiteRules []releaseModelRule `json:"providerSiteRules"`
}

func emptyModelCapabilityConfig() modelCapabilityConfig {
	cfg := modelCapabilityConfig{}
	cfg.Properties.InputFormat.SupportsText = true
	cfg.Properties.OutputFormat.SupportsText = true
	return cfg
}

func decodeModelCapabilityConfig(raw []byte) *modelCapabilityConfig {
	if len(raw) == 0 {
		return nil
	}
	var cfg modelCapabilityConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	return &cfg
}

// canonicalModelConfig:PG 的 jsonb 文本输出会带空格，内存实现保留原始字节；
// 信封与 syncId 必须使用同一份紧凑 JSON，否则同配置会产生不同的同步指纹。
func canonicalModelConfig(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}

func parseManualModelCapabilityConfig(raw any) (*modelCapabilityConfig, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var cfg modelCapabilityConfig
	if err := json.Unmarshal(encoded, &cfg); err != nil {
		return nil, err
	}
	if cfg.Properties.ContextWindow <= 0 || cfg.Properties.ContextWindow > 10_000_000 {
		return nil, errors.New("上下文窗口必须大于 0 且不超过 10,000,000")
	}
	if cfg.OptionSpecs.MaxOutputTokens.Max <= 0 || cfg.OptionSpecs.MaxOutputTokens.Max > 10_000_000 {
		return nil, errors.New("最大输出 Token 必须大于 0 且不超过 10,000,000")
	}
	if err := normalizeReasoningLevel(cfg.OptionSpecs.ReasoningLevel); err != nil {
		return nil, err
	}
	// 文本输入/输出是客户端完整配置的必要叶子；其余能力保持管理员的选择。
	cfg.Properties.InputFormat.SupportsText = true
	cfg.Properties.OutputFormat.SupportsText = true
	return &cfg, nil
}

// normalizeReasoningLevel:客户端 schema 要求档位非空且不重复、映射可编译为 CEL 对象；
// 服务端只做结构校验与首尾空白归一，表达式语义仍由客户端编译器负责。
func normalizeReasoningLevel(level *modelReasoningLevel) error {
	if level == nil {
		return nil
	}
	if len(level.Values) == 0 {
		return errors.New("思考强度至少需要一个档位")
	}
	seen := make(map[string]struct{}, len(level.Values))
	values := make([]string, 0, len(level.Values))
	for _, value := range level.Values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return errors.New("思考强度档位不能为空")
		}
		if _, exists := seen[trimmed]; exists {
			return errors.New("思考强度档位不能重复")
		}
		seen[trimmed] = struct{}{}
		values = append(values, trimmed)
	}
	if strings.TrimSpace(level.Map) == "" {
		return errors.New("思考强度映射不能为空")
	}
	level.Values = values
	level.Map = strings.TrimSpace(level.Map)
	return nil
}

type compiledReleaseRule struct {
	modelRE   *regexp.Regexp
	apiTypeRE *regexp.Regexp
	baseURLRE *regexp.Regexp
	config    map[string]any
}

type compiledReleaseCapabilities struct {
	revision          int64
	contentDigest     [32]byte
	modelRules        []compiledReleaseRule
	modelAPIRules     []compiledReleaseRule
	providerSiteRules []compiledReleaseRule
}

var (
	compiledReleaseMu    sync.RWMutex
	compiledReleaseCache *compiledReleaseCapabilities
)

func compileCapabilityPattern(pattern string, ignoreCase bool) *regexp.Regexp {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil
	}
	prefix := "^(?:"
	if ignoreCase {
		prefix = "(?i)^(?:"
	}
	compiled, err := regexp.Compile(prefix + pattern + ")$")
	if err != nil {
		return nil
	}
	return compiled
}

func loadCompiledReleaseCapabilities(active *store.ReleaseRecord) (*compiledReleaseCapabilities, error) {
	if active == nil || len(active.Content) == 0 {
		return nil, nil
	}
	digest := sha256.Sum256(active.Content)
	compiledReleaseMu.RLock()
	cached := compiledReleaseCache
	compiledReleaseMu.RUnlock()
	if cached != nil && cached.revision == active.Revision && cached.contentDigest == digest {
		return cached, nil
	}
	var content struct {
		Config struct {
			ModelConfigRules releaseModelConfigRules `json:"modelConfigRules"`
		} `json:"config"`
	}
	if err := json.Unmarshal(active.Content, &content); err != nil {
		return nil, err
	}
	rules := content.Config.ModelConfigRules
	out := &compiledReleaseCapabilities{
		revision:          active.Revision,
		contentDigest:     digest,
		modelRules:        make([]compiledReleaseRule, 0, len(rules.ModelRules)),
		modelAPIRules:     make([]compiledReleaseRule, 0, len(rules.ModelAPIRules)),
		providerSiteRules: make([]compiledReleaseRule, 0, len(rules.ProviderSiteRules)),
	}
	for _, r := range rules.ModelRules {
		if re := compileCapabilityPattern(r.ModelMatch, true); re != nil {
			out.modelRules = append(out.modelRules, compiledReleaseRule{modelRE: re, config: r.Config})
		}
	}
	for _, r := range rules.ModelAPIRules {
		re := compileCapabilityPattern(r.ModelMatch, true)
		if re == nil {
			continue
		}
		var apiRE *regexp.Regexp
		if strings.TrimSpace(r.APITypeMatch) != "" {
			apiRE = compileCapabilityPattern(r.APITypeMatch, false)
			if apiRE == nil {
				continue
			}
		}
		out.modelAPIRules = append(out.modelAPIRules, compiledReleaseRule{modelRE: re, apiTypeRE: apiRE, config: r.Config})
	}
	for _, r := range rules.ProviderSiteRules {
		re := compileCapabilityPattern(r.ModelMatch, true)
		if re == nil {
			continue
		}
		var urlRE *regexp.Regexp
		if strings.TrimSpace(r.BaseURLMatch) != "" {
			urlRE = compileCapabilityPattern(r.BaseURLMatch, false)
			if urlRE == nil {
				continue
			}
		}
		out.providerSiteRules = append(out.providerSiteRules, compiledReleaseRule{modelRE: re, baseURLRE: urlRE, config: r.Config})
	}
	compiledReleaseMu.Lock()
	compiledReleaseCache = out
	compiledReleaseMu.Unlock()
	return out, nil
}

func analyzeModelCapabilities(ctx context.Context, deps *Deps, modelID string) (modelCapabilityAnalysis, error) {
	active, err := deps.Store.GetActiveRelease(ctx)
	if err != nil {
		return modelCapabilityAnalysis{ModelID: modelID, Config: emptyModelCapabilityConfig()}, err
	}
	compiled, err := loadCompiledReleaseCapabilities(active)
	if err != nil {
		return modelCapabilityAnalysis{ModelID: modelID, Config: emptyModelCapabilityConfig()}, err
	}
	return analyzeModelCapabilitiesCompiled(compiled, modelID, deps.Env.GatewayAPIType, deps.Env.GatewayAPIBaseURL)
}

func analyzeModelCapabilitiesCompiled(compiled *compiledReleaseCapabilities, modelID, apiType, baseURL string) (modelCapabilityAnalysis, error) {
	analysis := modelCapabilityAnalysis{
		ModelID: modelID,
		Config:  emptyModelCapabilityConfig(),
	}
	if compiled == nil {
		return analysis, nil
	}
	rev := compiled.revision
	analysis.ReleaseRevision = &rev
	merged := map[string]any{}
	apply := func(cfg map[string]any) {
		merged = overlayModelConfigMap(merged, cfg)
		analysis.MatchedRules++
	}
	for _, rule := range compiled.modelRules {
		if rule.modelRE.MatchString(modelID) {
			apply(rule.config)
		}
	}
	for _, rule := range compiled.modelAPIRules {
		if !rule.modelRE.MatchString(modelID) {
			continue
		}
		if rule.apiTypeRE != nil && !rule.apiTypeRE.MatchString(apiType) {
			continue
		}
		apply(rule.config)
	}
	trimmedBase := strings.TrimRight(baseURL, "/")
	for _, rule := range compiled.providerSiteRules {
		if !rule.modelRE.MatchString(modelID) {
			continue
		}
		if rule.baseURLRE != nil && !rule.baseURLRE.MatchString(trimmedBase) {
			continue
		}
		apply(rule.config)
	}
	if len(merged) > 0 {
		raw, err := json.Marshal(merged)
		if err != nil {
			return analysis, err
		}
		var cfg modelCapabilityConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return analysis, err
		}
		cfg.Properties.InputFormat.SupportsText = true
		cfg.Properties.OutputFormat.SupportsText = true
		analysis.Config = cfg
	}
	analysis.Complete = analysis.Config.Properties.ContextWindow > 0 &&
		analysis.Config.OptionSpecs.MaxOutputTokens.Max > 0
	return analysis, nil
}

// overlayModelConfigMap:与客户端 ConfigOverlay 一致的对象深合并（后者覆盖前者）。
func overlayModelConfigMap(base, next map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	for key, value := range next {
		if value == nil {
			continue
		}
		nextObject, nextIsObject := value.(map[string]any)
		if !nextIsObject {
			base[key] = value
			continue
		}
		baseObject, baseIsObject := base[key].(map[string]any)
		if !baseIsObject {
			baseObject = map[string]any{}
		}
		base[key] = overlayModelConfigMap(baseObject, nextObject)
	}
	return base
}

func effectiveAnalysisModelCapabilities(ctx context.Context, deps *Deps, model store.PlatformModelRecord) (*modelCapabilityConfig, error) {
	analyzed, err := analyzeModelCapabilities(ctx, deps, model.ModelID)
	if err != nil {
		return nil, err
	}
	return effectiveAnalysisModelCapabilitiesFrom(analyzed, model)
}

func effectiveAnalysisModelCapabilitiesCompiled(deps *Deps, compiled *compiledReleaseCapabilities, model store.PlatformModelRecord, apiType string) (*modelCapabilityConfig, error) {
	analyzed, err := analyzeModelCapabilitiesCompiled(compiled, model.ModelID, apiType, deps.Env.GatewayAPIBaseURL)
	if err != nil {
		return nil, err
	}
	return effectiveAnalysisModelCapabilitiesFrom(analyzed, model)
}

func effectiveAnalysisModelCapabilitiesFrom(analyzed modelCapabilityAnalysis, model store.PlatformModelRecord) (*modelCapabilityConfig, error) {
	if model.ConfigMode != modelConfigManual {
		return &analyzed.Config, nil
	}
	if decodeModelCapabilityConfig(model.ModelConfig) == nil {
		return nil, nil
	}

	// manual 是客户端稀疏覆盖：缺省 reasoning 能力应继承 active Release，显式叶子仍由 manual 覆盖。
	baseRaw, err := json.Marshal(analyzed.Config)
	if err != nil {
		return nil, err
	}
	var base map[string]any
	if err := json.Unmarshal(baseRaw, &base); err != nil {
		return nil, err
	}
	var manual map[string]any
	if err := json.Unmarshal(model.ModelConfig, &manual); err != nil || manual == nil {
		return nil, nil
	}
	merged := overlayModelConfigMap(base, manual)
	mergedRaw, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	return decodeModelCapabilityConfig(mergedRaw), nil
}

func capabilityPatternMatches(pattern, value string, ignoreCase bool) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	prefix := "^(?:"
	if ignoreCase {
		prefix = "(?i)^(?:"
	}
	compiled, err := regexp.Compile(prefix + pattern + ")$")
	return err == nil && compiled.MatchString(value)
}

func registerModelCapabilityRoutes(group *gin.RouterGroup, deps *Deps) {
	group.POST("/models/analyze", func(c *gin.Context) {
		if _, ok := requireRoot(c.Request.Context(), deps, c); !ok {
			return
		}
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		modelID, ok := trimmedRequired(body["modelId"], 1, 200)
		if !ok {
			c.JSON(400, fail(400, "模型 ID 不合法"))
			return
		}
		analysis, err := analyzeModelCapabilities(c.Request.Context(), deps, modelID)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		c.JSON(200, okData(analysis))
	})

	group.PUT("/models/:modelId/config", func(c *gin.Context) {
		admin, ok := requireRoot(c.Request.Context(), deps, c)
		if !ok {
			return
		}
		body, ok := readObjectBody(c)
		if !ok {
			c.JSON(400, fail(400, "请求参数不合法"))
			return
		}
		mode, ok := trimmedRequired(body["mode"], 1, 20)
		if !ok || (mode != modelConfigRecommended && mode != modelConfigManual) {
			c.JSON(400, fail(400, "配置模式必须是 recommended 或 manual"))
			return
		}
		var encoded []byte
		if mode == modelConfigManual {
			raw, exists := body["config"]
			if !exists || raw == nil {
				c.JSON(400, fail(400, "手动配置缺少 config"))
				return
			}
			cfg, err := parseManualModelCapabilityConfig(raw)
			if err != nil {
				c.JSON(400, fail(400, err.Error()))
				return
			}
			encoded, err = jsonMarshalNoHTML(cfg)
			if err != nil {
				internalError(c, deps, err)
				return
			}
		}
		updated, err := deps.Store.SetModelConfig(c.Request.Context(), c.Param("modelId"), mode, encoded)
		if err != nil {
			internalError(c, deps, err)
			return
		}
		if updated == nil {
			c.JSON(404, fail(404, "模型不存在"))
			return
		}
		deps.ConfigEvents.Emit(events.DomainModels)
		writeAudit(c.Request.Context(), deps, admin, "model.config.update", "model", updated.ModelID, map[string]any{"mode": mode})
		c.JSON(200, okData(gin.H{"model": toPublicModel(updated)}))
	})
}
