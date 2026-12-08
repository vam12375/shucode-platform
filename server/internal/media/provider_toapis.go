package media

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

func toapisSeedanceModel(upstream string) bool {
	return upstream == "seedance-2" || upstream == "seedance-2-fast" || upstream == "seedance-2-mini" || upstream == "seedance-2.5-ext" || upstream == "seedance-2-5"
}

// toapisVideoModel lists the video models with an explicitly implemented
// ToAPIs adapter.  Keep this separate from toapisSeedanceModel: the latter is
// also used by the Seedance-only duration normalizer and must not make
// unrelated models look like Seedance.
func toapisVideoModel(upstream string) bool {
	return toapisSeedanceModel(upstream) || toapisMiniMaxModel(upstream) || toapisWanModel(upstream) || upstream == "kling-4.0" || toapisMagiModel(upstream)
}

func validateToAPIsModel(m Model) error {
	if m.Kind == "image" {
		return validateToAPIsImageModel(m)
	}
	capability, ok := toapisModelCapabilities(m.UpstreamModel)
	if m.Kind != "video" || !ok || m.GenerateAudio && !capability.nativeAudioToggle {
		return ErrInvalid
	}
	if toapisMagiModel(m.UpstreamModel) {
		if m.EffectiveBillingUnit() != BillingUnitSecond || len(m.Resolutions) != 1 || m.Resolutions[0] != "1080p" {
			return ErrInvalid
		}
		if c := m.VideoReference; c != nil && (c.PriceMicro != m.PriceMicro || c.CostMicro != m.CostMicro) {
			return ErrInvalid
		}
	}
	for _, resolution := range m.Resolutions {
		if !toapisResolutionSupported(m.UpstreamModel, resolution) {
			return ErrInvalid
		}
	}
	if m.MinDuration != 0 || m.MaxDuration != 0 {
		if m.MinDuration < capability.minDuration || m.MaxDuration > capability.maxDuration || m.MinDuration > m.MaxDuration {
			return ErrInvalid
		}
	}
	for _, duration := range m.Durations {
		if duration < capability.minDuration || duration > capability.maxDuration {
			return ErrInvalid
		}
	}
	unit := m.EffectiveBillingUnit()
	if toapisWanModel(m.UpstreamModel) && (unit != BillingUnitSecond || m.VideoReference != nil && m.VideoReference.MaxDurationSeconds > 15) {
		return ErrInvalid
	}
	if unit != BillingUnitSecond && unit != BillingUnitRequest && unit != BillingUnitToken {
		return ErrInvalid
	}
	if unit == BillingUnitRequest && m.PriceMicro <= 0 {
		return ErrInvalid
	}
	if unit == BillingUnitToken && m.TokenPriceMicroPerMillion <= 0 {
		return ErrInvalid
	}
	if m.TokenPriceMicroPerMillion < 0 || m.TokenPriceMicroPerMillion > maxMediaTokenRateMicro || m.TokenCostMicroPerMillion < 0 || m.TokenCostMicroPerMillion > maxMediaTokenRateMicro {
		return ErrInvalid
	}
	if m.UpstreamModel == "seedance-2.5-ext" && unit != BillingUnitRequest || m.UpstreamModel == "seedance-2-5" && unit != BillingUnitToken {
		return ErrInvalid
	}
	if c := m.VideoReference; c != nil && (!capability.videoReference || c.MaxDurationSeconds > capability.maxDuration || (m.UpstreamModel != "seedance-2-5" && (c.TokenCostMicroPerMillion != 0 || c.TokenPriceMicroPerMillion != 0))) {
		return ErrInvalid
	}
	return nil
}

func (p Provider) submitToAPIs(ctx context.Context, m Model, r CanvasRequest, images []string, video string) (string, error) {
	if toapisMagiModel(m.UpstreamModel) {
		videos := []string{}
		if video != "" {
			videos = append(videos, video)
		}
		return p.submitToAPIsMagi(ctx, m, r, images, videos, nil)
	}
	if toapisWanModel(m.UpstreamModel) && r.ReferenceMode == "frames" && video != "" {
		return "", ErrInvalid
	}
	if validateToAPIsInput(m, r.Resolution, r.AspectRatio, r.Duration, len(images), video != "") != nil {
		return "", ErrInvalid
	}
	if video != "" && !ValidURL(video) {
		return "", ErrInvalid
	}
	ratio := providerVideoRatio(r.AspectRatio)
	if toapisMiniMaxModel(m.UpstreamModel) && len(images) > 0 && video == "" {
		// H3 首尾帧按输入图片自适应；具体画幅会被上游忽略，不能沿用 Seedance 的固定比例参数。
		ratio = "adaptive"
	}
	body := map[string]any{"model": m.UpstreamModel, "prompt": r.Prompt, "resolution": toapisWireResolution(m.UpstreamModel, r.Resolution), "aspect_ratio": ratio, "duration": r.Duration}
	capability, _ := toapisModelCapabilities(m.UpstreamModel)
	if !capability.nativeAudioToggle {
		body["watermark"] = false
	} else {
		body["generate_audio"] = m.GenerateAudio
		if r.GenerateAudio != nil {
			body["generate_audio"] = *r.GenerateAudio
		}
	}
	if len(images) > 0 {
		media := make([]map[string]string, 0, len(images))
		for i, image := range images {
			if !ValidURL(image) {
				return "", ErrInvalid
			}
			role := "first_frame"
			if video != "" {
				role = "reference_image"
			} else if i == 1 {
				role = "last_frame"
			}
			media = append(media, map[string]string{"url": image, "role": role})
		}
		body["image_with_roles"] = media
	}
	if video != "" {
		body["video_with_roles"] = []map[string]string{{"url": video, "role": "reference_video"}}
		if m.UpstreamModel == "kling-4.0" {
			// Kling keeps the source video's soundtrack through its metadata
			// option; it is not the generic generate_audio switch.
			body["metadata"] = map[string]bool{"keep_original_sound": true}
		}
	}
	var out struct {
		ID string `json:"id"`
	}
	applyToAPIsWanParameters(body, m)
	if err := p.request(ctx, "POST", "/v1/videos/generations", body, &out); err != nil {
		return "", err
	}
	if publicVideoTaskID(out.ID) == "" {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.ID, nil
}

func (p Provider) submitToAPIsMagi(ctx context.Context, m Model, r CanvasRequest, images, videos, audios []string) (string, error) {
	if r.AspectRatio == "" {
		r.AspectRatio = "16:9"
	}
	if err := validateMagiInput(m, r, len(images), len(videos), len(audios)); err != nil {
		return "", err
	}
	for _, urls := range [][]string{images, videos, audios} {
		for _, raw := range urls {
			if !ValidURL(raw) {
				return "", ErrInvalid
			}
		}
	}
	audio := m.GenerateAudio
	if r.GenerateAudio != nil {
		audio = *r.GenerateAudio
	}
	body := map[string]any{
		"model": m.UpstreamModel, "prompt": strings.TrimSpace(r.Prompt),
		"duration": r.Duration, "aspect_ratio": r.AspectRatio, "resolution": r.Resolution,
		"generate_audio": audio,
	}
	if r.Seed != nil {
		body["seed"] = *r.Seed
	}
	switch {
	case r.ReferenceMode == "multimodal" || len(videos)+len(audios) > 0:
		body["video_generation_mode"] = "reference_to_video"
		if len(images) > 0 {
			body["image_urls"] = images
		}
		if len(videos) > 0 {
			body["video_urls"] = videos
		}
		if len(audios) > 0 {
			body["audio_urls"] = audios
		}
	case len(images) > 0:
		body["video_generation_mode"] = "first_frame_image_to_video"
		body["image_urls"] = images[:1]
		if len(images) == 2 {
			body["last_frame_url"] = images[1]
		}
	default:
		body["video_generation_mode"] = "text_to_video"
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := p.request(ctx, "POST", "/v1/videos/generations", body, &out); err != nil {
		return "", err
	}
	if publicVideoTaskID(out.ID) == "" {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.ID, nil
}

// MAGI-2 的模式互斥，须在准入和提交时用同一份边界，避免把确定的本地拒绝留到提交之后。
func validMagiSeconds(seconds int64) bool {
	return seconds >= 4 && seconds <= 30
}

func validateMagiInput(m Model, r CanvasRequest, images, videos, audios int) error {
	if !isToAPIsMagi(m) || r.Duration < 4 || r.Duration > 30 || !m.DurationSupported(r.Duration) ||
		r.Resolution != "1080p" || !slices.Contains(m.Resolutions, r.Resolution) ||
		!slices.Contains(ModelAspectRatios(m), r.AspectRatio) || r.ReturnLastFrame != nil ||
		!boundedNonempty(strings.TrimSpace(r.Prompt), 8000) || r.Seed != nil && (*r.Seed < 0 || *r.Seed > 2147483647) {
		return ErrInvalid
	}
	switch r.ReferenceMode {
	case "frames", "":
		if r.ReferenceMode == "frames" || videos+audios == 0 {
			if images > 2 || videos+audios > 0 {
				return ErrInvalid
			}
			return nil
		}
	case "multimodal":
	default:
		return ErrInvalid
	}
	c := CanvasCapabilitiesFor(m)
	if c == nil || images+videos+audios == 0 || images > c.MaxImages || videos > c.MaxVideos || audios > c.MaxAudios {
		return ErrInvalid
	}
	return nil
}

func (p Provider) queryToAPIs(ctx context.Context, id string) (ProviderResult, error) {
	var result ProviderResult
	if publicVideoTaskID(id) == "" {
		return result, ErrInvalid
	}
	var out struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Billing struct {
			Status string `json:"status"`
		} `json:"billing"`
		Error  providerErrorResponse `json:"error"`
		Result struct {
			Type string `json:"type"`
			Data []struct {
				URL string `json:"url"`
			} `json:"data"`
		} `json:"result"`
		Usage struct {
			CompletionTokens int64  `json:"completion_tokens"`
			TotalTokens      int64  `json:"total_tokens"`
			ChargeType       string `json:"charge_type"`
			OutputSeconds    int64  `json:"output_seconds"`
		} `json:"usage"`
	}
	diagnostic, err := p.requestDiagnostic(ctx, "GET", "/v1/videos/generations/"+id, nil, &out)
	out.Error.Diagnostic = diagnostic
	if err != nil {
		return result, err
	}
	if out.ID != id {
		return result, fmt.Errorf("provider_invalid_response")
	}
	result.Error = out.Error
	result.BillingStatus = out.Billing.Status
	result.Usage.CompletionTokens = out.Usage.CompletionTokens
	result.Usage.TotalTokens = out.Usage.TotalTokens
	result.Usage.ChargeType = out.Usage.ChargeType
	result.Usage.OutputSeconds = out.Usage.OutputSeconds
	switch out.Status {
	case "queued", "failed":
		result.Status = out.Status
	case "in_progress":
		result.Status = "running"
	case "completed":
		if out.Result.Type != "video" || len(out.Result.Data) != 1 || !ValidURL(out.Result.Data[0].URL) {
			return ProviderResult{}, fmt.Errorf("provider_video_missing")
		}
		result.Status = "succeeded"
	default:
		// 供应商未知状态不能碰巧命中 Ark 归一化终态，避免未完成任务被当作成功结算。
		result.Status = "unknown"
	}
	if len(out.Result.Data) > 0 {
		result.Content.VideoURL = out.Result.Data[0].URL
	}
	return result, nil
}
