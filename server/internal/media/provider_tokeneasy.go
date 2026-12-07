package media

import (
	"context"
	"fmt"
	"strings"
)

const tokenEasyVideoPath = "/v1/maas/videos"

func (p Provider) submitTokenEasy(ctx context.Context, m Model, r CanvasRequest, images, videos, audios []string) (string, error) {
	if m.Adapter != tokenEasyAdapter {
		return "", ErrInvalid
	}
	if err := validateTokenEasyCanvasInput(m, r, len(images), len(videos), len(audios)); err != nil {
		return "", err
	}
	for _, urls := range [][]string{images, videos} {
		for _, url := range urls {
			if !ValidURL(url) {
				return "", ErrInvalid
			}
		}
	}
	content := videoContent(r.Prompt, images, "")
	if r.ReferenceMode == "multimodal" || len(videos) > 0 {
		content = referenceContent(r.Prompt, images, videos, nil)
	}
	metadata := map[string]any{"ratio": providerVideoRatio(r.AspectRatio), "watermark": false}
	if r.ReferenceMode == "multimodal" && len(images) > 0 && len(videos) == 0 {
		metadata["mode"] = "r2v"
	}
	// TokenEasy 使用 MaaS 任务路径，尺寸、比例与出声选项分别在 size、metadata、extra 中声明。
	// 直接复用 Ark 请求会丢失这些参数，并访问不存在的任务接口。
	body := map[string]any{
		"model":    m.UpstreamModel,
		"duration": r.Duration,
		"size":     strings.ToUpper(r.Resolution),
		"content":  content,
		"metadata": metadata,
	}
	if m.GenerateAudio {
		generateAudio := true
		if r.GenerateAudio != nil {
			generateAudio = *r.GenerateAudio
		}
		body["extra"] = map[string]bool{"generate_audio": generateAudio}
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := p.request(ctx, "POST", tokenEasyVideoPath, body, &out); err != nil {
		return "", err
	}
	if out.ID == "" || strings.ContainsAny(out.ID, "/?#") {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.ID, nil
}
