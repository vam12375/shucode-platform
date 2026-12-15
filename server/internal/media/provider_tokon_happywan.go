package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const (
	tokonHappyWanSubmitPath = "/api/v1/services/aigc/video-generation/video-synthesis"
	tokonHappyWanTaskPath   = "/api/v1/tasks/"
)

type happyWanMedia struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type happyWanVideoUsage struct {
	Input  json.RawMessage `json:"input_video_duration"`
	Output json.RawMessage `json:"output_video_duration"`
}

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
	var media []happyWanMedia
	for _, group := range []struct {
		role string
		urls []string
	}{{"reference_image", images}, {"reference_video", videos}, {"reference_audio", audios}} {
		for index, url := range group.urls {
			if !ValidURL(url) {
				return "", ErrInvalid
			}
			role := group.role
			if r.ReferenceMode != "multimodal" {
				role = "first_frame"
				if index == 1 {
					role = "last_frame"
				}
			}
			media = append(media, happyWanMedia{Type: role, URL: url})
		}
	}
	body := struct {
		Model string `json:"model"`
		Input struct {
			Prompt string          `json:"prompt"`
			Media  []happyWanMedia `json:"media,omitempty"`
		} `json:"input"`
		Parameters struct {
			Resolution        string `json:"resolution"`
			Ratio             string `json:"ratio"`
			Duration          int    `json:"duration"`
			ReferenceTaskType string `json:"reference_task_type,omitempty"`
			Audio             *bool  `json:"audio,omitempty"`
			ReturnLastFrame   *bool  `json:"return_last_frame,omitempty"`
		} `json:"parameters"`
	}{Model: m.UpstreamModel}
	body.Input.Prompt, body.Input.Media = r.Prompt, media
	// 七折会拒绝可选参数。八折按渠道能力发送音频、尾帧和续写参数。
	body.Parameters.Resolution = strings.ToUpper(r.Resolution)
	body.Parameters.Ratio = providerVideoRatio(r.AspectRatio)
	body.Parameters.Duration = r.Duration
	if tokonHappyWanGroup(m) == tokonHappyWanEightGroup {
		audio := m.GenerateAudio
		if r.GenerateAudio != nil {
			audio = *r.GenerateAudio
		}
		body.Parameters.Audio = &audio
		body.Parameters.ReturnLastFrame = r.ReturnLastFrame
		body.Parameters.ReferenceTaskType = r.VideoOperation
	}
	var out struct {
		Output struct {
			TaskID string `json:"task_id"`
		} `json:"output"`
	}
	if _, err := p.requestDiagnostic(ctx, http.MethodPost, tokonHappyWanSubmitPath, body, &out, http.Header{"X-DashScope-Async": {"enable"}}); err != nil {
		return "", err
	}
	if providerTaskID(out.Output.TaskID) == "" {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.Output.TaskID, nil
}

func (p Provider) queryTokonHappyWan(ctx context.Context, id string) (ProviderResult, error) {
	if providerTaskID(id) == "" || !upstreamurl.IsTokonBase(p.BaseURL) {
		return ProviderResult{}, ErrInvalid
	}
	var task struct {
		Output struct {
			Status       string `json:"task_status"`
			VideoURL     string `json:"video_url"`
			LastFrameURL string `json:"last_frame_url"`
			Code         string `json:"code"`
			Message      string `json:"message"`
		} `json:"output"`
		Usage happyWanVideoUsage `json:"usage"`
	}
	diagnostic, err := p.requestDiagnostic(ctx, http.MethodGet, tokonHappyWanTaskPath+id, nil, &task)
	var upstream *providerHTTPError
	if strings.EqualFold(task.Output.Status, "UNKNOWN") || (errors.As(err, &upstream) && upstream.status == http.StatusNotFound) {
		// 旧任务可能只在 Ark 查询接口可见，沿用原任务 ID 只读核对。两条查询都找不到任务时保留用量待核对。
		if old, legacyErr := p.queryLegacyTokonHappyWan(ctx, id); legacyErr == nil {
			switch old.Status {
			case "queued", "running", "succeeded", "failed", "cancelled", "expired":
				return old, nil
			}
		}
		if err == nil {
			err = &providerHTTPError{status: http.StatusNotFound, diagnostic: diagnostic}
		}
	}
	result := ProviderResult{}
	result.Error.Diagnostic = diagnostic
	if err != nil {
		return result, err
	}
	result.Status = task.Output.Status
	result.Content.VideoURL = task.Output.VideoURL
	result.Content.LastFrameURL = task.Output.LastFrameURL
	result.InputVideoDuration = task.Usage.Input
	// usage.duration 包含输入视频时长，不能作为成片用量。
	result.OutputVideoDuration = task.Usage.Output
	if task.Output.Code != "" {
		result.Error.Code = diagnosticText(task.Output.Code, p.Key)
		result.Error.Diagnostic.Code = result.Error.Code
	}
	if task.Output.Message != "" {
		result.Error.Diagnostic.Message = diagnosticText(task.Output.Message, p.Key)
	}
	return normalizeHappyWanTask(id, result), nil
}

func (p Provider) queryLegacyTokonHappyWan(ctx context.Context, id string) (ProviderResult, error) {
	var task struct {
		ProviderResult
		Duration json.RawMessage    `json:"duration"`
		Usage    happyWanVideoUsage `json:"usage"`
	}
	diagnostic, err := p.requestDiagnostic(ctx, http.MethodGet, "/contents/generations/tasks/"+id, nil, &task)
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
	return normalizeHappyWanTask(id, result), nil
}

func normalizeHappyWanTask(id string, result ProviderResult) ProviderResult {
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
	return result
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
