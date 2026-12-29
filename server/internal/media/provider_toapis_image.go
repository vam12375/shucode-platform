package media

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

func toapisImageModelSupported(upstream string) bool {
	return upstream == nanoBanana3Model || upstream == "gpt-image-2" || upstream == "gpt-image-2.5-flare" || upstream == "gpt-image-2.5-sunburst"
}

func toapisImageRatios(upstream string) []string {
	if upstream == nanoBanana3Model {
		return []string{"1:1", "auto", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9", "1:4", "4:1", "1:8", "8:1"}
	}
	ratios := []string{"1:1", "3:2", "2:3", "4:3", "3:4", "5:4", "4:5", "16:9", "9:16"}
	if upstream == "gpt-image-2" {
		return append(ratios, "2:1", "1:2", "21:9", "9:21")
	}
	return append(ratios, "21:9")
}

func validateToAPIsImageModel(m Model) error {
	if m.Kind != "image" || m.Adapter != "toapis" || !toapisImageModelSupported(m.UpstreamModel) || m.ImageTask != "" && !nanoBanana3(m) ||
		len(m.Resolutions) != 1 || !slices.Contains(imageTiers(m), m.Resolutions[0]) || m.TokonSeedream ||
		m.GenerateAudio || m.VideoReference != nil || len(m.Durations) != 0 || m.MinDuration != 0 || m.MaxDuration != 0 {
		return ErrInvalid
	}
	return nil
}

func validateToAPIsImageInput(m Model, r CanvasRequest, images int) error {
	if validateToAPIsImageModel(m) != nil || r.Resolution != m.Resolutions[0] || !slices.Contains(ModelAspectRatios(m), r.AspectRatio) || r.Duration != 0 || len(r.VideoReferences) > 0 || images < 0 || images > MaxReferenceImages(m) {
		return ErrInvalid
	}
	if nanoBanana3(m) {
		return validateNanoBanana3Input(m, r, images)
	}
	if r.ImageOptions != nil {
		return ErrInvalid
	}
	return nil
}

// 图片可能同步返回 URL，也可能只确认异步任务；两种受理证据不能混入同一个字符串。
type ProviderImageSubmission struct {
	URL         string
	TaskID      string
	Outputs     []ImageOutput
	InputImages *int
}

type ProviderImageResult struct {
	Status  string
	URL     string
	Outputs []ImageOutput
	Error   providerErrorResponse
}

func firstFrameResolution(m Model) string {
	if m.Adapter == "toapis" && toapisImageModelSupported(m.UpstreamModel) && len(m.Resolutions) == 1 {
		return m.Resolutions[0]
	}
	return "2K"
}

func (p Provider) SubmitImage(ctx context.Context, m Model, prompt, image string, ratios ...string) (ProviderImageSubmission, error) {
	if pricedSeedreamImage(m) {
		ratio := "auto"
		if len(ratios) > 0 {
			ratio = ratios[0]
		}
		images := []string{}
		if image != "" {
			images = append(images, image)
		}
		return p.submitPricedSeedreamImage(ctx, m, CanvasRequest{Prompt: prompt, Resolution: "2K", AspectRatio: ratio}, images)
	}
	if p.Adapter != "toapis" {
		url, err := p.Image(ctx, m, prompt, image, ratios...)
		return ProviderImageSubmission{URL: url}, err
	}
	ratio := "1:1"
	if len(ratios) > 0 {
		ratio = ratios[0]
	}
	var images []string
	if image != "" {
		images = []string{image}
	}
	return p.SubmitCanvasImage(ctx, m, CanvasRequest{Prompt: prompt, Resolution: firstFrameResolution(m), AspectRatio: ratio}, images)
}

func (p Provider) SubmitCanvasImage(ctx context.Context, m Model, r CanvasRequest, images []string) (ProviderImageSubmission, error) {
	if pricedSeedreamImage(m) {
		return p.submitPricedSeedreamImage(ctx, m, r, images)
	}
	if p.Adapter != "toapis" {
		url, err := p.CanvasImage(ctx, m, r, images)
		return ProviderImageSubmission{URL: url}, err
	}
	if validateToAPIsImageInput(m, r, len(images)) != nil || !nanoBanana3(m) && strings.TrimSpace(r.Prompt) == "" {
		return ProviderImageSubmission{}, ErrInvalid
	}
	for _, image := range images {
		if !ValidURL(image) {
			return ProviderImageSubmission{}, ErrInvalid
		}
	}
	body := toapisImageBody(m, r, images)
	var out struct {
		ID string `json:"id"`
	}
	if err := p.request(ctx, "POST", "/v1/images/generations", body, &out); err != nil {
		return ProviderImageSubmission{}, err
	}
	if providerTaskID(out.ID) == "" {
		return ProviderImageSubmission{}, fmt.Errorf("provider_task_missing")
	}
	return ProviderImageSubmission{TaskID: out.ID}, nil
}

func toapisImageBody(m Model, r CanvasRequest, images []string) map[string]any {
	if nanoBanana3(m) {
		return nanoBanana3Body(m, r, images)
	}
	resolution := r.Resolution
	if m.UpstreamModel == "gpt-image-2" {
		resolution = strings.ToLower(resolution)
	}
	// size 在此协议中是比例；复用 Ark 的像素尺寸或提示词后缀会改变请求语义。
	body := map[string]any{"model": m.UpstreamModel, "prompt": r.Prompt, "resolution": resolution, "size": r.AspectRatio, "n": 1}
	if m.UpstreamModel == "gpt-image-2" {
		body["response_format"] = "url"
	} else {
		body["quality"] = "high"
	}
	if len(images) > 0 {
		body["reference_images"] = images
	}
	return body
}

func (p Provider) QueryImage(ctx context.Context, id string) (ProviderImageResult, error) {
	return p.QueryCanvasImage(ctx, id, Model{}, CanvasRequest{})
}

type toapisImageItem struct {
	URL          string `json:"url"`
	Size         string `json:"size"`
	OutputFormat string `json:"output_format"`
}

func (p Provider) QueryCanvasImage(ctx context.Context, id string, m Model, r CanvasRequest) (ProviderImageResult, error) {
	if p.Adapter != "toapis" || providerTaskID(id) == "" {
		return ProviderImageResult{}, ErrInvalid
	}
	var out struct {
		ID     string                `json:"id"`
		Model  string                `json:"model"`
		Status string                `json:"status"`
		Error  providerErrorResponse `json:"error"`
		Usage  struct {
			ChargeType string `json:"charge_type"`
			Results    *int   `json:"results"`
		} `json:"usage"`
		Result struct {
			Type string            `json:"type"`
			Data []toapisImageItem `json:"data"`
		} `json:"result"`
	}
	diagnostic, err := p.requestDiagnostic(ctx, "GET", "/v1/images/generations/"+id, nil, &out)
	out.Error.Diagnostic = diagnostic
	if err != nil {
		return ProviderImageResult{}, err
	}
	if out.ID != id || nanoBanana3(m) && out.Model != "" && out.Model != m.UpstreamModel {
		return ProviderImageResult{}, fmt.Errorf("provider_invalid_response")
	}
	result := ProviderImageResult{Error: out.Error}
	switch out.Status {
	case "pending", "queued":
		result.Status = "queued"
	case "in_progress":
		result.Status = "running"
	case "failed":
		result.Status = "failed"
	case "completed":
		if out.Result.Type != "image" {
			return ProviderImageResult{}, fmt.Errorf("provider_image_missing")
		}
		if nanoBanana3(m) {
			if out.Usage.ChargeType != "" && out.Usage.ChargeType != "per_image" || out.Usage.Results != nil && *out.Usage.Results != len(out.Result.Data) {
				return ProviderImageResult{}, fmt.Errorf("provider_image_billing_missing")
			}
			return nanoBanana3Result(m, r, out.Result.Data)
		}
		if len(out.Result.Data) != 1 || !ValidURL(out.Result.Data[0].URL) {
			return ProviderImageResult{}, fmt.Errorf("provider_image_missing")
		}
		result.Status, result.URL = "succeeded", out.Result.Data[0].URL
	default:
		result.Status = "unknown"
	}
	return result, nil
}
