package media

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const tokonVideoTaskPath = "/contents/generations/tasks"

func (p Provider) submitTokonHappyWan(ctx context.Context, m Model, r CanvasRequest, images, videos, audios []string) (string, error) {
	if !validTokonHappyWanModel(m) || !upstreamurl.IsTokonBase(p.BaseURL) ||
		!m.DurationSupported(r.Duration) || !slices.Contains(m.Resolutions, r.Resolution) || !slices.Contains(ModelAspectRatios(m), r.AspectRatio) {
		return "", ErrInvalid
	}
	r.AssetIDs = images
	r.VideoReferences = make([]CanvasVideoReference, len(videos))
	r.AudioAssetIDs = audios
	if validateCanvasOptions(m, r) != nil {
		return "", ErrInvalid
	}
	if r.ReferenceMode != "multimodal" && (len(images) > 2 || len(videos)+len(audios) != 0) {
		return "", ErrInvalid
	}
	for _, urls := range [][]string{images, videos, audios} {
		for _, url := range urls {
			if !ValidURL(url) {
				return "", ErrInvalid
			}
		}
	}
	content := videoContent(r.Prompt, images, "")
	if r.ReferenceMode == "multimodal" {
		content = referenceContent(r.Prompt, images, videos, audios)
	}
	// Tokon 使用统一 content 协议和 generate_audio 字段，由渠道转换为 HappyWan 原生请求。
	body := map[string]any{
		"model": m.UpstreamModel, "content": content, "resolution": r.Resolution,
		"ratio": providerVideoRatio(r.AspectRatio), "duration": r.Duration, "watermark": false,
	}
	if m.GenerateAudio {
		audio := true
		if r.GenerateAudio != nil {
			audio = *r.GenerateAudio
		}
		body["generate_audio"] = audio
	}
	if r.ReturnLastFrame != nil {
		body["return_last_frame"] = *r.ReturnLastFrame
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := p.request(ctx, http.MethodPost, tokonVideoTaskPath, body, &out); err != nil {
		return "", err
	}
	if providerTaskID(out.ID) == "" {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.ID, nil
}

func (p Provider) queryTokonHappyWan(ctx context.Context, id string) (ProviderResult, error) {
	if providerTaskID(id) == "" || !upstreamurl.IsTokonBase(p.BaseURL) {
		return ProviderResult{}, ErrInvalid
	}
	var task struct {
		ProviderResult
		Duration json.RawMessage `json:"duration"`
		Usage    struct {
			Input  json.RawMessage `json:"input_video_duration"`
			Output json.RawMessage `json:"output_video_duration"`
		} `json:"usage"`
	}
	diagnostic, err := p.requestDiagnostic(ctx, http.MethodGet, tokonVideoTaskPath+"/"+id, nil, &task)
	result := task.ProviderResult
	result.Error.Diagnostic = diagnostic
	if err != nil {
		return result, err
	}
	result.InputVideoDuration = task.Usage.Input
	result.OutputVideoDuration = task.Usage.Output
	if len(result.OutputVideoDuration) == 0 {
		result.OutputVideoDuration = task.Duration
	}
	switch strings.ToLower(result.Status) {
	case "pending", "queued":
		result.Status = "queued"
	case "running", "in_progress":
		result.Status = "running"
	case "succeeded", "completed":
		result.Status = "succeeded"
		if result.Content.VideoURL == "" {
			result.Content.VideoURL = upstreamurl.TokonOrigin + "/v1/videos/" + id + "/content"
		}
	case "canceled", "cancelled":
		result.Status = "cancelled"
	case "failed", "expired":
		result.Status = strings.ToLower(result.Status)
	}
	return result, nil
}

func tokonHappyWanMilliseconds(raw json.RawMessage) int64 {
	var seconds float64
	if json.Unmarshal(raw, &seconds) != nil || !finitePositive(seconds) || seconds > tokonHappyWanMaxDuration {
		return 0
	}
	return int64(math.Round(seconds * 1000))
}

func validHappyWanUsage(p Project, m Model, input, output int64) bool {
	if output < 2000 || output > tokonHappyWanMaxDuration*1000 {
		return false
	}
	if !videoReferenceRequested(&p) {
		return input == 0
	}
	return m.VideoReference != nil && m.VideoReference.InputSecondPricing &&
		input >= 2000 && input <= int64(m.VideoReference.MaxDurationSeconds)*1000
}
