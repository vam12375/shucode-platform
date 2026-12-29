package media

import (
	"fmt"
	"slices"
	"strings"
)

const nanoBanana3Model = "gemini-nano-banana-3"

func nanoBanana3(m Model) bool {
	return m.Kind == "image" && m.Adapter == "toapis" && m.UpstreamModel == nanoBanana3Model
}

func nanoBanana3Format(format string) string {
	format = strings.ToLower(format)
	if format == "jpg" {
		return "jpeg"
	}
	return format
}

// 归一化供应商接受的别名，不改写用于幂等比对的原始画布请求。
func nanoBanana3Options(r CanvasRequest) ImageOptions {
	if r.ImageOptions == nil {
		return ImageOptions{}
	}
	o := *r.ImageOptions
	o.Background = strings.ToLower(o.Background)
	o.OutputFormat = nanoBanana3Format(o.OutputFormat)
	o.Grounding = strings.ToLower(o.Grounding)
	if o.Grounding == "none" {
		o.Grounding = ""
	}
	o.ThinkingLevel = strings.ToLower(o.ThinkingLevel)
	if o.ThinkingLevel == "minimal" {
		o.ThinkingLevel = "min"
	}
	o.MediaResolution = strings.ToLower(o.MediaResolution)
	return o
}

func validateNanoBanana3Input(m Model, r CanvasRequest, images int) error {
	if r.Kind != "" && r.Kind != "image" || r.Count < 0 || r.Count > 1 || r.Seed != nil || r.GenerateAudio != nil ||
		r.ReturnLastFrame != nil || r.VideoOperation != "" || r.ReferenceMode != "" || len(r.AudioAssetIDs) > 0 || r.PortraitKey != "" {
		return ErrInvalid
	}
	o := nanoBanana3Options(r)
	if o.Size != "" || o.LayerDecomposition || o.MaxImages != 0 || o.TextRecognition || o.Watermark != nil || o.OptimizePromptMode != "" || o.SafetyIdentifier != "" {
		return ErrInvalid
	}
	if !slices.Contains([]string{"", "auto", "transparent", "opaque"}, o.Background) ||
		!slices.Contains([]string{"", "web", "image", "web_image"}, o.Grounding) ||
		!slices.Contains([]string{"", "auto", "min", "medium", "high"}, o.ThinkingLevel) ||
		!slices.Contains([]string{"", "low", "medium", "high", "ultra_high"}, o.MediaResolution) {
		return ErrInvalid
	}
	blank := strings.TrimSpace(r.Prompt) == ""
	if m.ImageTask == "svg_layering" {
		if blank && images == 0 || o.OutputFormat != "" && o.OutputFormat != "svg" || o.Background == "transparent" ||
			o.Grounding != "" || o.MediaResolution != "" && o.MediaResolution != "high" {
			return ErrInvalid
		}
		return nil
	}
	if o.OutputFormat != "" && o.OutputFormat != "png" && o.OutputFormat != "jpeg" ||
		o.OutputFormat == "jpeg" && (o.Background == "transparent" || m.ImageTask == "layer") {
		return ErrInvalid
	}
	if m.ImageTask == "upscale" {
		if !blank || images == 0 || o.Background != "" || o.Grounding != "" || o.ThinkingLevel != "" || o.MediaResolution != "" {
			return ErrInvalid
		}
	} else if blank {
		return ErrInvalid
	}
	return nil
}

func nanoBanana3Body(m Model, r CanvasRequest, images []string) map[string]any {
	metadata := map[string]any{"resolution": r.Resolution}
	body := map[string]any{"model": m.UpstreamModel, "metadata": metadata, "n": 1, "response_format": "url"}
	if m.ImageTask != "" {
		body["task"] = m.ImageTask
	}
	if m.ImageTask != "upscale" {
		body["size"] = r.AspectRatio
		if strings.TrimSpace(r.Prompt) != "" {
			body["prompt"] = r.Prompt
		}
	}
	if len(images) > 0 {
		body["image_urls"] = images
	}
	o := nanoBanana3Options(r)
	if o.Background != "" {
		body["background"] = o.Background
	}
	if o.OutputFormat != "" {
		body["output_format"] = o.OutputFormat
	}
	if o.Grounding != "" {
		metadata["grounding"] = o.Grounding
	}
	if o.ThinkingLevel != "" {
		metadata["thinkingConfig"] = map[string]string{"thinkingLevel": o.ThinkingLevel}
	}
	if o.MediaResolution != "" {
		metadata["media_resolution"] = o.MediaResolution
	}
	return body
}

func nanoBanana3Result(m Model, r CanvasRequest, items []toapisImageItem) (ProviderImageResult, error) {
	// n 固定为 1 仍可能返回多张图。保留供应商原始顺序，先验证整组再交给下载和结算。
	svg := m.ImageTask == "svg_layering"
	if len(items) == 0 || len(items) > 30 ||
		m.ImageTask == "upscale" && len(items) > min(len(r.AssetIDs), MaxReferenceImages(m)) ||
		svg && (len(items) != 2 || nanoBanana3Format(items[0].OutputFormat) != "svg" || nanoBanana3Format(items[1].OutputFormat) != "png") {
		return ProviderImageResult{}, fmt.Errorf("provider_image_missing")
	}
	o := nanoBanana3Options(r)
	if o.Background == "auto" {
		o.Background = ""
	}
	outputs := make([]ImageOutput, len(items))
	for i, item := range items {
		if !ValidURL(item.URL) {
			return ProviderImageResult{}, fmt.Errorf("provider_image_missing")
		}
		format := nanoBanana3Format(item.OutputFormat)
		if !svg {
			// 默认位图格式随任务而异。上游未标明时只约束明确要求的格式，其余在落盘时从文件头读取。
			expected := o.OutputFormat
			if m.ImageTask == "layer" || o.Background == "transparent" {
				expected = "png"
			}
			if format == "" {
				format = expected
			}
			if format != "" && format != "png" && format != "jpeg" || expected != "" && format != expected {
				return ProviderImageResult{}, fmt.Errorf("provider_invalid_response")
			}
		}
		size := item.Size
		if svg && i == 0 {
			// SVG 不提供像素尺寸，画布尺寸跟随同一任务的 PNG 预览图。
			size = items[1].Size
		}
		w, h, valid := imagePixelSize(size)
		if !valid || w > 16384 || h > 16384 {
			return ProviderImageResult{}, fmt.Errorf("provider_image_size_mismatch")
		}
		outputs[i] = ImageOutput{ResultURL: item.URL, Width: w, Height: h, OutputFormat: format, Background: o.Background}
	}
	primary := 0
	if svg {
		primary = 1
	}
	return ProviderImageResult{Status: "succeeded", URL: items[primary].URL, Outputs: outputs}, nil
}
