package media

import "slices"

const maxCanvasReferenceSeconds = 30

type CanvasCapabilities struct {
	Modes              []string `json:"modes"`
	MaxImages          int      `json:"maxImages"`
	MaxVideos          int      `json:"maxVideos"`
	MaxAudios          int      `json:"maxAudios"`
	MaxTotalReferences int      `json:"maxTotalReferences"`
	MaxVideoSeconds    int      `json:"maxVideoSeconds"`
	MaxAudioSeconds    int      `json:"maxAudioSeconds"`
	GenerateAudio      bool     `json:"generateAudio"`
	AudioOnlyReference bool     `json:"audioOnlyReference,omitempty"`
	Seed               bool     `json:"seed,omitempty"`
	ReturnLastFrame    bool     `json:"returnLastFrame"`
	VideoExtend        bool     `json:"videoExtend,omitempty"`
}

// 能力来自明确适配的上游型号；旧目录的两图首尾帧能力不能冒充全能参考。
func CanvasCapabilitiesFor(m Model) *CanvasCapabilities {
	if m.IsTokonHappyWan() {
		eightFold := tokonHappyWanGroup(m) == tokonHappyWanEightGroup
		c := &CanvasCapabilities{
			Modes: []string{"frames", "multimodal"}, MaxImages: tokonHappyWanMaxReferenceImages,
			MaxAudios: 10, MaxTotalReferences: 70, MaxAudioSeconds: tokonHappyWanMaxDuration,
			GenerateAudio: eightFold, ReturnLastFrame: eightFold, AudioOnlyReference: true,
		}
		if ref := m.VideoReference; ref != nil && ref.InputSecondPricing {
			c.MaxVideos, c.MaxVideoSeconds = 10, ref.MaxDurationSeconds
			c.VideoExtend = eightFold
		}
		return c
	}
	if m.Kind == "video" && m.Adapter == tokenEasyAdapter && tokenEasySeedanceModel(m.UpstreamModel) {
		// 目录的 frames 模式同时承载纯文本、首帧入口；第二张尾帧由 TokenEasy 独立准入校验拒绝。
		c := &CanvasCapabilities{
			Modes: []string{"frames", "multimodal"}, MaxImages: tokenEasyMaxReferenceImages,
			MaxTotalReferences: tokenEasyMaxReferenceImages + tokenEasyMaxReferenceVideos,
			GenerateAudio:      m.GenerateAudio,
		}
		if m.VideoReference != nil && m.VideoReference.TokenPriceMicroPerMillion > 0 {
			c.MaxVideos = tokenEasyMaxReferenceVideos
			c.MaxVideoSeconds = min(tokenEasyMaxReferenceSeconds, m.VideoReference.MaxDurationSeconds)
		}
		return c
	}
	if m.Kind == "video" && m.Adapter == "toapis" && toapisWanModel(m.UpstreamModel) {
		c := &CanvasCapabilities{Modes: []string{"frames", "multimodal"}, MaxImages: 10, MaxAudios: 5, MaxTotalReferences: 20, MaxVideoSeconds: 15, MaxAudioSeconds: 15, GenerateAudio: m.GenerateAudio}
		if m.VideoReference != nil && m.VideoReference.PriceMicro > 0 {
			c.MaxVideos = 5
			c.MaxVideoSeconds = min(15, m.VideoReference.MaxDurationSeconds)
		}
		return c
	}
	if isToAPIsMagi(m) {
		upstream, _ := toapisModelCapabilities(m.UpstreamModel)
		c := &CanvasCapabilities{
			Modes: []string{"frames", "multimodal"}, MaxImages: upstream.maxImages,
			MaxTotalReferences: upstream.maxImages + upstream.maxVideos + upstream.maxAudios,
			GenerateAudio:      true, Seed: true,
		}
		if ref := m.VideoReference; ref != nil {
			c.MaxImages = min(c.MaxImages, ref.MaxImages)
			c.MaxVideos, c.MaxVideoSeconds = upstream.maxVideos, ref.MaxDurationSeconds
			if ref.MaxAudioSeconds > 0 {
				c.MaxAudios, c.MaxAudioSeconds = upstream.maxAudios, ref.MaxAudioSeconds
				c.AudioOnlyReference = true
			}
		}
		return c
	}
	adapter := m.Adapter
	if adapter == "" {
		// 历史目录未写adapter时provider一直默认Ark，能力投影必须与真实执行协议一致。
		adapter = "ark"
	}
	tokon26 := adapter == "ark" && tokonSeedance26(m.UpstreamModel)
	arkLong := adapter == "ark" && (seedance25Model(m.UpstreamModel) || tokon26)
	arkFlash := arkLong && (seedance25FlashModel(m.UpstreamModel) || m.UpstreamModel == tokonSeedance26FlashModel)
	toapis25 := adapter == "toapis" && (m.UpstreamModel == "seedance-2-5" || m.UpstreamModel == "seedance-2.5-ext")
	if m.Kind != "video" || !(adapter == "ark" && (seedance20Model(m.UpstreamModel) || arkLong) || adapter == "toapis" && (toapisSeedanceModel(m.UpstreamModel) || m.UpstreamModel == "kling-4.0")) {
		return nil
	}
	maxImages, maxVideos, maxAudios, maxVideoSeconds, maxAudioSeconds := 9, 0, 3, 15, 15
	maxTotalReferences := 12
	if arkLong || toapis25 {
		// Seedance 2.5、2.6：单次最多 50 个参考素材（30 图 + 10 视频 + 10 音频）。
		maxImages, maxAudios, maxTotalReferences = 30, 10, 50
	}
	if arkFlash {
		// Flash 的参考容量低于基础版，按具体型号限制，避免同家族判定放行上游超限请求。
		maxImages, maxAudios, maxTotalReferences = 10, 5, 20
	}
	if arkLong {
		maxVideoSeconds, maxAudioSeconds = maxCanvasReferenceSeconds, maxCanvasReferenceSeconds
	}
	if adapter == "toapis" && m.UpstreamModel == "kling-4.0" {
		if capability, ok := toapisModelCapabilities(m.UpstreamModel); ok {
			maxImages, maxVideos, maxVideoSeconds = capability.maxImages, capability.maxVideos, capability.maxDuration
			maxAudios = 0
		}
	}
	c := &CanvasCapabilities{
		Modes: []string{"frames", "multimodal"}, MaxImages: maxImages, MaxVideos: maxVideos, MaxAudios: maxAudios,
		MaxTotalReferences: maxTotalReferences, MaxVideoSeconds: maxVideoSeconds, MaxAudioSeconds: maxAudioSeconds,
		GenerateAudio: m.GenerateAudio, ReturnLastFrame: adapter == "ark", AudioOnlyReference: tokon26,
	}
	// 含视频报价必须有可用的计费口径：按次请求已含全部输入；按秒/Token 仍需配置参考费率。
	referencePriced := m.VideoReference != nil && (m.VideoReference.PriceMicro > 0 || m.VideoReference.TokenPriceMicroPerMillion > 0 || m.EffectiveBillingUnit() == BillingUnitRequest)
	if referencePriced && (!tokon26 || m.VideoReference.TokenPriceMicroPerMillion > 0) {
		switch {
		case arkFlash:
			c.MaxVideos = 5
		case adapter == "toapis" && m.UpstreamModel == "kling-4.0":
			if capability, ok := toapisModelCapabilities(m.UpstreamModel); ok {
				c.MaxVideos = capability.maxVideos
			}
		case arkLong || toapis25:
			c.MaxVideos = 10
		default:
			c.MaxVideos = 3
		}
		c.MaxVideoSeconds = min(c.MaxVideoSeconds, m.VideoReference.MaxDurationSeconds)
	}
	return c
}

func validateCanvasOptions(m Model, r CanvasRequest) error {
	imageCount := len(r.AssetIDs)
	if r.PortraitKey != "" {
		if r.Kind != "video" || r.ReferenceMode != "multimodal" || r.VideoOperation != "" || m.Adapter != "" && m.Adapter != "ark" || len(r.PortraitKey) != 64 {
			return ErrPortrait
		}
		if _, err := portraitPrompt(r.Prompt, imageCount); err != nil {
			return err
		}
		imageCount++
	}
	if r.VideoOperation != "" {
		if r.VideoOperation != "extend" || r.Kind != "video" || !m.IsTokonHappyWan() ||
			tokonHappyWanGroup(m) != tokonHappyWanEightGroup || r.ReferenceMode != "multimodal" ||
			r.AspectRatio != "auto" || len(r.VideoReferences) != 1 || len(r.AssetIDs)+len(r.AudioAssetIDs) != 0 {
			return ErrInvalid
		}
	}
	if isToAPIsMagi(m) {
		return validateMagiInput(m, r, len(r.AssetIDs), len(r.VideoReferences), len(r.AudioAssetIDs))
	}
	if r.Seed != nil {
		return ErrInvalid
	}
	if m.Adapter == tokenEasyAdapter {
		return validateTokenEasyCanvasInput(m, r, len(r.AssetIDs), len(r.VideoReferences), len(r.AudioAssetIDs))
	}
	if tokonSeedance26(m.UpstreamModel) && r.ReferenceMode == "frames" && (imageCount > 2 || len(r.VideoReferences) > 0) {
		// 首尾帧不能混入普通参考素材，否则提交时会把首帧误作 reference_image。
		return ErrInvalid
	}
	if m.IsTokonHappyWan() && r.ReferenceMode != "multimodal" && len(r.VideoReferences) != 0 {
		return ErrInvalid
	}
	if r.ReferenceMode == "" && r.GenerateAudio == nil && r.ReturnLastFrame == nil && len(r.AudioAssetIDs) == 0 {
		return nil
	}
	c := CanvasCapabilitiesFor(m)
	if m.Adapter == "toapis" && toapisWanModel(m.UpstreamModel) && r.ReferenceMode == "frames" && (len(r.AssetIDs) > 2 || len(r.VideoReferences) > 0 || len(r.AudioAssetIDs) > 0) {
		return ErrInvalid
	}
	if r.Kind == "video" && r.Duration != 0 {
		minDuration, maxDuration := 4, 15
		if minimum, maximum, ok := SeedanceDurationRange(m); ok {
			minDuration, maxDuration = minimum, maximum
		} else if m.Adapter == "toapis" {
			if capability, ok := toapisModelCapabilities(m.UpstreamModel); ok {
				minDuration, maxDuration = capability.minDuration, capability.maxDuration
			}
		}
		if m.IsTokonHappyWan() {
			minDuration, maxDuration = tokonHappyWanMinDuration(m), tokonHappyWanMaxDuration
		}
		if r.Duration < minDuration || r.Duration > maxDuration {
			return ErrInvalid
		}
	}
	if c == nil || r.ReferenceMode != "" && !slices.Contains(c.Modes, r.ReferenceMode) {
		return ErrInvalid
	}
	// 旧版画布会随七折请求发送这两个开关，适配器只向支持参数的八折传递。
	if !m.IsTokonHappyWan() && (r.GenerateAudio != nil && !c.GenerateAudio || r.ReturnLastFrame != nil && !c.ReturnLastFrame) {
		return ErrInvalid
	}
	if r.ReferenceMode != "multimodal" && len(r.AudioAssetIDs) > 0 {
		return ErrInvalid
	}
	if r.ReferenceMode == "multimodal" && (imageCount > c.MaxImages || len(r.VideoReferences) > c.MaxVideos || len(r.AudioAssetIDs) > c.MaxAudios || imageCount+len(r.VideoReferences)+len(r.AudioAssetIDs) > c.MaxTotalReferences || len(r.AudioAssetIDs) > 0 && imageCount+len(r.VideoReferences) == 0 && !c.AudioOnlyReference) {
		return ErrInvalid
	}
	return nil
}
