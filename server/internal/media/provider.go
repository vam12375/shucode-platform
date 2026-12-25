package media

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

// Adapter 来自制作单冻结模型；密钥只在服务端解密。
type Provider struct {
	BaseURL, Key string
	Adapter      string
	Client       *http.Client
}

func (p Provider) request(ctx context.Context, method, path string, body any, out any) error {
	_, err := p.requestDiagnostic(ctx, method, path, body, out)
	return err
}
func (p Provider) requestDiagnostic(ctx context.Context, method, path string, body any, out any, headers ...http.Header) (ProviderDiagnostic, error) {
	var diagnostic ProviderDiagnostic
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return diagnostic, err
		}
	}
	baseURL := p.BaseURL
	dashScope := p.Adapter == tokonHappyWanAdapter && strings.HasPrefix(path, "/api/v1/")
	if dashScope {
		if !upstreamurl.IsTokonBase(baseURL) {
			return diagnostic, ErrInvalid
		}
		// HappyWan 的 DashScope 路径从 Tokon 根开始，保留控制台已配置的版本化地址。
		baseURL = upstreamurl.TokonOrigin
	}
	endpoint := upstreamurl.Join(baseURL, path)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(data))
	if err != nil {
		return diagnostic, err
	}
	for _, optional := range headers {
		for name, values := range optional {
			name = http.CanonicalHeaderKey(name)
			req.Header[name] = append(req.Header[name], values...)
		}
	}
	req.Header.Set("Authorization", "Bearer "+p.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return diagnostic, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return diagnostic, err
	}
	var failure struct {
		Error     providerErrorResponse `json:"error"`
		Code      string                `json:"code"`
		Message   string                `json:"message"`
		RequestID string                `json:"request_id"`
	}
	_ = json.Unmarshal(raw, &failure)
	diagnostic.HTTPStatus = resp.StatusCode
	for _, header := range []string{"X-Request-ID", "X-Tt-Logid", "Request-ID"} {
		if value := resp.Header.Get(header); value != "" {
			diagnostic.RequestID = diagnosticText(value, p.Key)
			break
		}
	}
	code, message := failure.Error.Code, failure.Error.Message
	if dashScope {
		// 原生 DashScope 错误使用顶层字段，Tokon 网关错误仍可能使用嵌套 error。
		code = cmp.Or(code, failure.Code)
		message = cmp.Or(message, failure.Message)
		diagnostic.RequestID = cmp.Or(diagnostic.RequestID, diagnosticText(failure.RequestID, p.Key))
	}
	diagnostic.Code = diagnosticText(code, p.Key)
	diagnostic.Message = diagnosticText(message, p.Key)
	diagnostic.Response = diagnosticJSON([]byte(failure.Error.Response), p.Key)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 旧实现丢弃message，root也无法排查；只保存脱敏错误响应，不保存请求或成功资产正文。
		diagnostic.Response = diagnosticJSON(raw, p.Key)
		if dashScope {
			code = diagnostic.Code
		}
		failureResult := &providerHTTPError{status: resp.StatusCode, detail: sanitizeProviderError(code), diagnostic: diagnostic}
		if resp.StatusCode == http.StatusTooManyRequests {
			failureResult.retryAfterAt = providerRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		}
		return diagnostic, failureResult
	}
	if err = json.Unmarshal(raw, out); err != nil {
		return diagnostic, fmt.Errorf("provider_invalid_response: %w", err)
	}
	return diagnostic, nil
}

func (p Provider) Image(ctx context.Context, m Model, prompt, image string, aspectRatios ...string) (string, error) {
	if p.Adapter != "" && p.Adapter != "ark" {
		return "", ErrInvalid
	}
	var out struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	// 原请求显式开启了供应商的可见 AI 水印；首帧图片也需关闭，避免标记进入后续视频参考。
	size := "2K"
	if len(aspectRatios) > 0 && aspectRatios[0] != "" {
		// 原首帧忽略 Brief 比例；复用画布图片参数归一，避免新增视频比例与首帧形状脱节。
		size, prompt = canvasImageParameters(m, CanvasRequest{Prompt: prompt, Resolution: "2K", AspectRatio: aspectRatios[0]})
	}
	body := map[string]any{"model": m.UpstreamModel, "prompt": prompt, "response_format": "url", "size": size, "watermark": false}
	// 无参考图时按脚本生成首帧；空 image 并非供应商合法的文生图参数。
	if image != "" {
		body["image"] = image
	}
	e := p.request(ctx, "POST", "/images/generations", body, &out)
	if e != nil {
		return "", e
	}
	if len(out.Data) != 1 || !ValidURL(out.Data[0].URL) {
		return "", fmt.Errorf("provider_image_missing")
	}
	return out.Data[0].URL, nil
}
func videoSubmitBody(m Model, b Brief, s ShotPlan, image string, referenceVideo ...string) map[string]any {
	video := ""
	if len(referenceVideo) > 0 && referenceVideo[0] != "" {
		video = referenceVideo[0]
	}
	return videoSubmitBodyWithImages(m, b, s, []string{image}, video)
}

func videoContent(prompt string, images []string, referenceVideo string, referenceAudio ...string) []any {
	content := []any{map[string]any{"type": "text", "text": prompt}}
	for i, image := range images {
		role := "first_frame"
		if referenceVideo != "" {
			role = "reference_image"
		} else if i == 1 {
			role = "last_frame"
		}
		content = append(content, map[string]any{"type": "image_url", "image_url": map[string]string{"url": image}, "role": role})
	}
	if referenceVideo != "" {
		content = append(content, map[string]any{"type": "video_url", "video_url": map[string]string{"url": referenceVideo}, "role": "reference_video"})
	}
	// 参考音频与原片同源，用于保住卡点；缺失时只是降级，不改变其他 content 项。
	if len(referenceAudio) > 0 && referenceAudio[0] != "" {
		content = append(content, map[string]any{"type": "audio_url", "audio_url": map[string]string{"url": referenceAudio[0]}, "role": "reference_audio"})
	}
	return content
}

func videoSubmitBodyWithImages(m Model, b Brief, s ShotPlan, images []string, referenceVideo string, referenceAudio ...string) map[string]any {
	// 原 true 会启用供应商可见水印；制作视频统一显式关闭，保留原首帧和视频参考语义。
	body := map[string]any{"model": m.UpstreamModel, "content": videoContent(s.Prompt, images, referenceVideo, referenceAudio...), "resolution": b.Resolution, "ratio": providerVideoRatio(b.AspectRatio), "duration": s.Duration, "watermark": false}
	applyArkSeedanceTaskOptions(body, m, images, referenceVideo != "" || len(referenceAudio) > 0 && referenceAudio[0] != "")
	// 只在模型显式开启时下发；Seedance 1.0 等不支持该参数的模型保持原请求不变。
	if m.GenerateAudio {
		// 声音随视频模型生成；旧独立后期和nativeAudio=false不能再关闭供应商原声。
		body["generate_audio"] = true
	}
	return body
}

func applyArkSeedanceTaskOptions(body map[string]any, m Model, images []string, multimodal bool) {
	if m.Adapter != "" && m.Adapter != "ark" || !(seedance25Model(m.UpstreamModel) || tokonSeedance26(m.UpstreamModel)) {
		return
	}
	if multimodal {
		// Tokon 的显式任务类型只对火山官方渠道有文档，Neptune 使用公共多模态参数。
		if !m.RequiresTokonSeedance() {
			body["omni_reference_task_type"] = "reference"
		}
	} else if len(images) > 0 {
		// 2.5 和 2.6 首尾帧任务只接受 adaptive，输出比例由首帧确定，不能沿用 2.0 的固定 ratio。
		body["ratio"] = "adaptive"
	}
}

func (p Provider) Submit(ctx context.Context, m Model, b Brief, s ShotPlan, image string) (string, error) {
	return p.SubmitWithReference(ctx, m, b, s, image, "")
}

func (p Provider) SubmitWithReference(ctx context.Context, m Model, b Brief, s ShotPlan, image, referenceVideo string) (string, error) {
	return p.SubmitWithReferenceImages(ctx, m, b, s, []string{image}, referenceVideo)
}

func (p Provider) SubmitWithReferenceImages(ctx context.Context, m Model, b Brief, s ShotPlan, images []string, referenceVideo string, referenceAudio ...string) (string, error) {
	if p.Adapter == tokonHappyWanAdapter {
		r := CanvasRequest{Kind: "video", ReferenceMode: b.ReferenceMode, Prompt: s.Prompt, Resolution: b.Resolution, AspectRatio: b.AspectRatio, Duration: s.Duration}
		var videos []string
		if referenceVideo != "" {
			videos = []string{referenceVideo}
			r.ReferenceMode = "multimodal"
		}
		if len(referenceAudio) == 1 && referenceAudio[0] == "" {
			referenceAudio = nil
		}
		return p.submitTokonHappyWan(ctx, m, r, images, videos, referenceAudio)
	}
	missingImage := "first_frame_required"
	if b.ReferenceMode == "multimodal" {
		missingImage = "reference_images_required"
	}
	if len(images) == 0 && !(referenceVideo != "" && toapisVideoOnlyReference(m)) {
		return "", fmt.Errorf("%s", missingImage)
	}
	for _, image := range images {
		if image == "" {
			return "", fmt.Errorf("%s", missingImage)
		}
	}
	if referenceVideo != "" && (m.VideoReference == nil || len(images) > m.VideoReference.MaxImages || len(images) == 0 && !(toapisVideoOnlyReference(m))) {
		return "", fmt.Errorf("video_reference_unsupported")
	}
	if p.Adapter == tokenEasyAdapter {
		r := CanvasRequest{Kind: "video", ReferenceMode: b.ReferenceMode, Prompt: s.Prompt, Resolution: b.Resolution, AspectRatio: b.AspectRatio, Duration: s.Duration}
		var videos, audios []string
		if referenceVideo != "" {
			videos = append(videos, referenceVideo)
			r.ReferenceMode = "multimodal"
		}
		if len(referenceAudio) > 0 && referenceAudio[0] != "" {
			audios = referenceAudio
		}
		return p.submitTokenEasy(ctx, m, r, images, videos, audios)
	}
	if b.ReferenceMode == "multimodal" || isToAPIsMagi(m) && referenceVideo != "" ||
		toapisWanModel(m.UpstreamModel) && m.Adapter == "toapis" && len(referenceAudio) > 0 && referenceAudio[0] != "" {
		// 单张图片也属于参考集合；原 videoContent 按有无参考视频选择角色，会误把纯图请求写成首尾帧。
		r := CanvasRequest{Kind: "video", ReferenceMode: "multimodal", Prompt: s.Prompt, Resolution: b.Resolution, AspectRatio: b.AspectRatio, Duration: s.Duration, AssetIDs: uniqueReferenceImageIDs(videoProductAssetIDs(b))}
		videos, audios := []string{}, []string{}
		if referenceVideo != "" {
			videos = append(videos, referenceVideo)
		}
		if len(referenceAudio) > 0 && referenceAudio[0] != "" {
			audios = append(audios, referenceAudio[0])
		}
		return p.CanvasMultimodalVideo(ctx, m, r, images, videos, audios)
	}
	if p.Adapter == "toapis" {
		return p.submitToAPIs(ctx, m, CanvasRequest{Prompt: s.Prompt, Resolution: b.Resolution, AspectRatio: b.AspectRatio, Duration: s.Duration}, images, referenceVideo)
	}
	if p.Adapter != "" && p.Adapter != "ark" {
		return "", ErrInvalid
	}
	var out struct {
		ID string `json:"id"`
	}
	err := p.request(ctx, "POST", "/contents/generations/tasks", videoSubmitBodyWithImages(m, b, s, images, referenceVideo, referenceAudio...), &out)
	if err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.ID, nil
}

type ProviderResult struct {
	Status              string                `json:"status"`
	BillingStatus       string                `json:"billingStatus,omitempty"`
	Duration            int64                 `json:"-"`
	InputVideoDuration  json.RawMessage       `json:"-"`
	OutputVideoDuration json.RawMessage       `json:"-"`
	Error               providerErrorResponse `json:"error"`
	Content             struct {
		VideoURL     string `json:"video_url"`
		LastFrameURL string `json:"last_frame_url"`
	} `json:"content"`
	Usage struct {
		CompletionTokens int64  `json:"completion_tokens"`
		TotalTokens      int64  `json:"total_tokens"`
		ChargeType       string `json:"charge_type,omitempty"`
		OutputSeconds    int64  `json:"output_seconds"`
	} `json:"usage"`
}

func (p Provider) Query(ctx context.Context, id string) (ProviderResult, error) {
	var out ProviderResult
	if p.Adapter == "toapis" {
		return p.queryToAPIs(ctx, id)
	}
	if p.Adapter == tokonHappyWanAdapter {
		return p.queryTokonHappyWan(ctx, id)
	}
	if p.Adapter != "" && p.Adapter != "ark" && p.Adapter != tokenEasyAdapter {
		return out, ErrInvalid
	}
	if strings.ContainsAny(id, "/?#") {
		return out, ErrInvalid
	}
	path := "/contents/generations/tasks/"
	if p.Adapter == tokenEasyAdapter {
		path = tokenEasyVideoPath + "/"
	}
	var task struct {
		ProviderResult
		Duration json.RawMessage `json:"duration"`
	}
	diagnostic, e := p.requestDiagnostic(ctx, "GET", path+id, nil, &task)
	out = task.ProviderResult
	// 同一整秒值可能以数字、字符串或带零小数返回。不能截断非整数，也不能因计量字段异常丢弃原成片。
	var duration json.Number
	if json.Unmarshal(task.Duration, &duration) == nil {
		whole, fraction, _ := strings.Cut(duration.String(), ".")
		if strings.Trim(fraction, "0") == "" {
			if seconds, err := strconv.ParseInt(whole, 10, 64); err == nil {
				out.Duration = seconds
			}
		}
	}
	out.Error.Diagnostic = diagnostic
	return out, e
}

func (p Provider) CanvasImage(ctx context.Context, m Model, r CanvasRequest, images []string) (string, error) {
	if p.Adapter != "" && p.Adapter != "ark" {
		return "", ErrInvalid
	}
	var out struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	size, prompt := canvasImageParameters(m, r)
	// 原请求的 true 会把“AI生成”直接烘焙进图片；显式关闭，不能仅省略并依赖上游默认值。
	body := map[string]any{"model": m.UpstreamModel, "prompt": prompt, "size": size, "response_format": "url", "watermark": false}
	if len(images) == 1 {
		body["image"] = images[0]
	} else if len(images) > 1 {
		body["image"] = images
	}
	if e := p.request(ctx, "POST", "/images/generations", body, &out); e != nil {
		return "", e
	}
	if len(out.Data) != 1 || !ValidURL(out.Data[0].URL) {
		return "", fmt.Errorf("provider_image_missing")
	}
	return out.Data[0].URL, nil
}
func (p Provider) CanvasVideo(ctx context.Context, m Model, r CanvasRequest, images []string, referenceVideos ...string) (string, error) {
	if p.Adapter == tokonHappyWanAdapter {
		return p.submitTokonHappyWan(ctx, m, r, images, referenceVideos, nil)
	}
	if err := validateCanvasOptions(m, r); err != nil {
		return "", err
	}
	if p.Adapter == tokenEasyAdapter {
		var videos []string
		if len(referenceVideos) > 0 && referenceVideos[0] != "" {
			videos = referenceVideos
		}
		return p.submitTokenEasy(ctx, m, r, images, videos, nil)
	}
	video := ""
	if len(referenceVideos) > 0 && referenceVideos[0] != "" {
		if !toapisMagiModel(m.UpstreamModel) && (m.VideoReference == nil || len(images) > m.VideoReference.MaxImages || len(images) == 0 && !(toapisVideoOnlyReference(m))) {
			return "", fmt.Errorf("video_reference_unsupported")
		}
		video = referenceVideos[0]
	}
	if p.Adapter == "toapis" {
		return p.submitToAPIs(ctx, m, r, images, video)
	}
	if p.Adapter != "" && p.Adapter != "ark" {
		return "", ErrInvalid
	}
	// 原 true 会把供应商水印写入视频；画布各生成模式也需显式关闭，不能依赖默认值。
	body := map[string]any{"model": m.UpstreamModel, "content": videoContent(r.Prompt, images, video), "resolution": r.Resolution, "ratio": providerVideoRatio(r.AspectRatio), "duration": r.Duration, "watermark": false}
	applyArkSeedanceTaskOptions(body, m, images, video != "")
	if m.GenerateAudio {
		body["generate_audio"] = true
		if r.GenerateAudio != nil {
			body["generate_audio"] = *r.GenerateAudio
		}
	}
	if r.ReturnLastFrame != nil {
		body["return_last_frame"] = *r.ReturnLastFrame
	}
	var out struct {
		ID string `json:"id"`
	}
	if e := p.request(ctx, "POST", "/contents/generations/tasks", body, &out); e != nil {
		return "", e
	}
	if out.ID == "" {
		return "", fmt.Errorf("provider_task_missing")
	}
	return out.ID, nil
}
