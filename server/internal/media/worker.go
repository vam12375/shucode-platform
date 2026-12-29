package media

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"math"
	"time"
)

func (p *Project) workerShotIndex() int {
	for i := range p.Shots {
		if p.Shots[i].Status != "succeeded" {
			return i
		}
	}
	return -1
}

// 串行执行只看当前镜头。普通视频不受 MAGI 的限频字段约束，已持久化的结果链接可直接下载。
func (p *Project) workerQueryAt() time.Time {
	i := p.workerShotIndex()
	if i < 0 {
		return time.Time{}
	}
	shot := &p.Shots[i]
	switch shot.Status {
	case "image_running":
		return shot.ImageNextQueryAt
	case "video_running", "video_ready":
		if shot.VideoNextQueryAt.IsZero() || (shot.Status == "video_ready" && shot.ResultURL != "") {
			return time.Time{}
		}
		modelID := p.Brief.VideoModel
		if request, direct := directGenerationRequest(*p); direct {
			modelID = request.ModelID
		}
		if model, err := FindModel(p.Models, modelID, "video"); err == nil && isToAPIsMagi(model) {
			return shot.VideoNextQueryAt
		}
	}
	return time.Time{}
}

func (s *Service) step(ctx context.Context, p *Project) error {
	directRequest, isDirect := directGenerationRequest(*p)
	index := p.workerShotIndex()
	if index < 0 {
		if p.CancelRequested {
			_, e := s.workerUpdate(ctx, p, func(v *Project) { v.Status = "cancelled" })
			return e
		}
		if isDirect {
			_, e := s.workerUpdate(ctx, p, func(v *Project) {
				v.Status = "completed"
				if len(v.Shots) > 0 {
					v.OutputAssetID = v.Shots[0].OutputAssetID
				}
			})
			return e
		}
		return s.compose(ctx, p)
	}
	shot := p.Shots[index]
	needsSubmission := shot.Status == "pending" || shot.Status == "image_ready"
	if !p.CancelRequested && needsSubmission {
		if p.Plan != nil {
			// 历史项目仍可读取；只有新的付费提交才复验全部选图的实际输入覆盖。
			if err := validateSelectedImageUsage(p.Brief, *p.Plan); err != nil {
				return s.failVideoReference(ctx, p, index, shot, err.Error())
			}
		}
		if err := validateFinishingPlan(p.Brief, narrationPlan(p)); err != nil {
			return s.failVideoReference(ctx, p, index, shot, err.Error())
		}
		// 只在新付费阶段前预检配置；已受理镜头即使配置撤销也必须继续查询、保存和结算。
		if err := s.validateFinishing(ctx, p.Brief); err != nil {
			return s.failVideoReference(ctx, p, index, shot, err.Error())
		}
		if p.Brief.Finishing != nil {
			// Logo是后期必需的冻结素材；只在新付费阶段前复验，已受理镜头仍继续结算。
			if err := s.validateBrandAsset(ctx, p, p.Brief.Finishing.Brand); err != nil {
				return s.failVideoReference(ctx, p, index, shot, err.Error())
			}
		}

	}
	update := func(fn func(*Shot)) *Project {
		next, e := s.workerUpdate(ctx, p, func(v *Project) {
			v.Status = "running"
			if v.CancelRequested {
				v.Status = "cancelling"
			}
			fn(&v.Shots[index])
		})
		if e != nil {
			return nil
		}
		return next
	}
	downloadVideo := func(model Model, rawURL string) error {
		latest, err := s.Repo.Get(ctx, p.TeamID, p.ID)
		if err != nil {
			return err
		}
		if latest == nil || index >= len(latest.Shots) {
			return ErrConflict
		}
		saved := latest.Shots[index]
		videoID := saved.OutputAssetID
		tokonSeconds := model.IsTokonSeedance25Flash() && usesVerifiedVideoOutputSeconds(model)
		outputSeconds := saved.ProviderOutputSeconds
		if videoID == "" {
			a, metadata, err := s.storeVideoOutput(ctx, p.TeamID, rawURL, saved.VideoTaskID, model)
			if err != nil {
				if update(func(v *Shot) { v.Status = "video_ready"; v.Error = "result_download_failed" }) == nil {
					return ErrConflict
				}
				return nil
			}
			videoID = a.ID
			if tokonSeconds && outputSeconds == 0 {
				// Tokon 的成功响应可能缺少有效 duration；用同一任务归档成片的实测时长核定用量。
				outputSeconds = measuredTokonOutputSeconds(model, saved.Plan.Duration, metadata)
			}
			// 视频先落盘并持久化身份；尾帧网络失败重放只下载尾帧，不重复下载或提交视频。
			if update(func(v *Shot) {
				v.OutputAssetID = videoID
				v.ProviderOutputSeconds = outputSeconds
			}) == nil {
				return ErrConflict
			}
		}
		tailID := saved.LastFrameAssetID
		// 旧版画布可能勾选七折不支持的尾帧回传。七折拿到成片后继续结算。
		if p.Canvas != nil && p.Canvas.ReturnLastFrame != nil && *p.Canvas.ReturnLastFrame && tailID == "" &&
			(!model.IsTokonHappyWan() || tokonHappyWanGroup(model) == tokonHappyWanEightGroup || saved.LastFrameResultURL != "") {
			if saved.LastFrameResultURL == "" {
				_, err := s.workerUpdate(ctx, p, func(v *Project) {
					v.Status, v.Error = "reconciliation_required", "last_frame_result_missing"
					v.Shots[index].Status, v.Shots[index].Error = "reconciliation_required", "last_frame_result_missing"
				})
				return err
			}
			tail, err := s.storeImageOutput(ctx, p.TeamID, saved.LastFrameResultURL)
			if err != nil {
				if update(func(v *Shot) { v.Status = "video_ready"; v.Error = "last_frame_download_failed" }) == nil {
					return ErrConflict
				}
				return nil
			}
			tailID = tail.ID
		}
		if tokonSeconds && outputSeconds == 0 || model.IsTokonHappyWan() && !validHappyWanUsage(*p, model, saved.ProviderInputMilliseconds, saved.ProviderOutputMilliseconds) {
			_, err := s.workerUpdate(ctx, p, func(v *Project) {
				v.Status, v.Error = "reconciliation_required", "provider_usage_missing"
				shot := &v.Shots[index]
				shot.Status, shot.Error, shot.LastFrameAssetID = v.Status, v.Error, tailID
			})
			return err
		}
		if update(func(v *Shot) {
			v.OutputAssetID = videoID
			v.LastFrameAssetID = tailID
			v.Status = "video_saved"
			if v.UsagePending {
				// 缺少用量不会改变已保存的生成结果。原准入身份保留给财务核对，后续镜头继续执行。
				v.Status = "succeeded"
			}
			v.Error = ""
		}) == nil {
			return ErrConflict
		}
		return nil
	}
	if p.CancelRequested && (needsSubmission || shot.Status == "failed") {
		if shot.ReservationID != "" {
			if e := s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); e != nil {
				return e
			}
		}
		_, e := s.workerUpdate(ctx, p, func(v *Project) {
			v.Status = "cancelled"
			v.Shots[index].clearPending()
		})
		return e
	}
	if shot.Status == "image_submitting" || shot.Status == "video_submitting" || shot.Status == "audio_submitting" {
		_, e := s.workerUpdate(ctx, p, func(v *Project) {
			v.Status = "reconciliation_required"
			v.Error = "provider_submission_unknown"
			v.Shots[index].Status = "reconciliation_required"
		})
		return e
	}
	if shot.Status == "failed" {
		_, e := s.workerUpdate(ctx, p, func(v *Project) {
			v.Status = "failed"
			if v.CancelRequested {
				v.Status = "cancelled"
			}
			v.Error = shot.Error
		})
		return e
	}
	kind := "video"
	modelID := p.Brief.VideoModel
	// 首帧文本本身不是生图授权；历史方案也必须显式选择 imageModel 才能开启新的生图阶段。
	if shot.Status == "pending" && p.Brief.ReferenceMode != "multimodal" && p.Brief.ImageModel != "" && shot.Plan.ImagePrompt != "" && shot.ImageAssetID == "" {
		kind = "image"
		modelID = p.Brief.ImageModel
	}
	if shot.Stage == "image" && shot.ReservationID != "" {
		kind = "image"
		modelID = p.Brief.ImageModel
	}
	if isDirect {
		kind = directRequest.Kind
		modelID = directRequest.ModelID
	}
	// 目录停用只拦截尚未提交的镜头，已经取得上游身份的任务仍需查询和结算。
	if needsSubmission && kind != "audio" {
		if err := s.Repo.checkModelEnabled(ctx, modelID, p.Brief.VideoModel); err != nil {
			if errors.Is(err, errModelNotConfigured) {
				return s.failVideoReference(ctx, p, index, shot, err.Error())
			}
			return err
		}
	}
	globalReferences := p.Canvas == nil && p.Brief.ReferenceMode == "multimodal"
	if !isDirect && needsSubmission && ((kind == "image" && modelID == "") || (kind == "video" && shot.Plan.AssetID == "" && shot.ImageAssetID == "" && !globalReferences)) {
		// 旧快照可能绕过新计划校验；缺首帧必须在准入前失败，不能发送空图后误判为未知受理。
		if shot.ReservationID != "" {
			if e := s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); e != nil {
				return e
			}
		}
		_, e := s.workerUpdate(ctx, p, func(v *Project) {
			v.Status = "failed"
			v.Error = "first_frame_required"
			v.Shots[index].Status = "failed"
			v.Shots[index].Error = "first_frame_required"
			v.Shots[index].clearPending()
		})
		return e
	}
	m, e := FindModel(p.Models, modelID, kind)
	if e != nil {
		return e
	}
	m, e = s.routedModel(ctx, p, index, shot, m, kind)
	if e != nil {
		return e
	}
	submissionPlan := shot.Plan
	if kind == "video" && needsSubmission {
		if err := validateBriefReferenceMode(p.Brief); err != nil {
			return s.failVideoReference(ctx, p, index, shot, "provider_input_unsupported")
		}
		referenceBrief := p.Brief
		if p.Brief.ImageAnalysisFirst {
			referenceBrief = storyShotBrief(referenceBrief, shot.Plan)
			referenceBrief.ImageAnalysisFirst = false
			if shot.Plan.Creative != nil && shot.Plan.Creative.Source == "generated" {
				referenceBrief.ReferenceMode = ""
			}
		}
		if err := validateBriefReferenceImages(referenceBrief, m); err != nil {
			return s.failVideoReference(ctx, p, index, shot, err.Error())
		}
		submissionPlan, e = finishingGenerationPlan(p, shot.Plan)
		if e != nil {
			return s.failVideoReference(ctx, p, index, shot, e.Error())
		}
	}
	if kind == "image" && m.Adapter == "toapis" && shot.Status == "pending" {
		request := CanvasRequest{Prompt: shot.Plan.ImagePrompt, Resolution: firstFrameResolution(m), AspectRatio: p.Brief.AspectRatio}
		images := 0
		if shot.Plan.AssetID != "" || shot.ImageAssetID != "" {
			images = 1
		}
		if isDirect {
			request, images = directRequest, len(directRequest.AssetIDs)
		}
		if validateToAPIsImageInput(m, request, images) != nil {
			// 旧快照也需在准入前校验冻结图片 SKU，确定性输入拒绝不能成为未知付费请求。
			return s.failVideoReference(ctx, p, index, shot, "provider_input_unsupported")
		}
	}
	if kind == "video" && m.Adapter == "toapis" && !isCanvasMultimodal(p) && needsSubmission {
		resolution, ratio, images := p.Brief.Resolution, p.Brief.AspectRatio, 1
		if isDirect {
			resolution, ratio, images = directRequest.Resolution, directRequest.AspectRatio, len(directRequest.AssetIDs)
		} else if isWholeVideoReferenceExecution(p) {
			images = len(wholeReferenceImageIDs(p, shot))
		}
		video := videoReferenceRequested(p)
		if globalReferences {
			// 全局参考集合已按多模态能力校验；这里只检查真实输出参数，不能套用两图首尾帧上限。
			images, video = 0, false
		}
		if validateToAPIsInput(m, resolution, ratio, shot.Plan.Duration, images, video) != nil {
			// 历史或损坏快照也必须在准入前校验型号输入，不能把本地确定性拒绝误当未知上游受理。
			return s.failVideoReference(ctx, p, index, shot, "provider_input_unsupported")
		}
	}
	if isCanvasMultimodal(p) && needsSubmission {
		check := directRequest
		check.VideoReferences = append([]CanvasVideoReference{}, check.VideoReferences...)
		for i := range check.VideoReferences {
			if check.VideoReferences[i].StartSeconds != nil && i < len(shot.CanvasVideoAssetIDs) {
				check.VideoReferences[i].ReferenceClipAssetID = shot.CanvasVideoAssetIDs[i]
			}
		}
		if _, err := s.validateCanvasMultimodal(ctx, p.TeamID, m, check); err != nil {
			return s.failVideoReference(ctx, p, index, shot, err.Error())
		}
	}
	var referenceVideoURL, referenceAudioURL string
	// 生图和生成视频前都要复验原片、片段及绑定音频。受理后再读输入既重复探测和哈希，
	// 也会因输入被删除而错误释放已受理身份，阻断原任务的查询、下载和结算。
	if needsSubmission && videoReferenceRequested(p) && !isCanvasMultimodal(p) {
		videoModelID := p.Brief.VideoModel
		if isDirect {
			videoModelID = directRequest.ModelID
		}
		videoModel, findErr := FindModel(p.Models, videoModelID, "video")
		if findErr != nil || videoModel.VideoReference == nil {
			return s.failVideoReference(ctx, p, index, shot, "video_reference_unsupported")
		}
		clip, clipErr := s.ensureVideoReferenceClip(ctx, p, shot, videoModel.VideoReference.MaxDurationSeconds)
		if clipErr != nil {
			return s.failVideoReference(ctx, p, index, shot, clipErr.Error())
		}
		capability, toapisModel := toapisModelCapabilities(videoModel.UpstreamModel)
		if videoModel.Adapter == "toapis" && toapisModel && clip.Size > capability.referenceMaxBytes {
			// ToAPIs 素材上限低于平台存储上限；准入前按校验后的实际片段大小拒绝，避免付费后才发现超限。
			return s.failVideoReference(ctx, p, index, shot, "video_reference_clip_size_limit")
		}
		referenceVideoURL = clip.URL
		// 参考音频只延长卡点一致性，未绑定或超出能力上限时降级为无音频请求，不能阻断付费生成。
		segmentDuration := shot.Plan.SourceEnd - shot.Plan.SourceStart
		if videoModel.VideoReference.MaxAudioSeconds > 0 &&
			segmentDuration > 0 &&
			segmentDuration <= float64(videoModel.VideoReference.MaxAudioSeconds)+.001 {
			audio, audioErr := s.ensureReferenceAudio(ctx, p, shot)
			if audioErr != nil {
				return s.failVideoReference(ctx, p, index, shot, audioErr.Error())
			}
			referenceAudioURL = audio.URL
		}
	}
	if shot.Status == "audio_generated" {
		return s.saveBatchAudio(ctx, p, index, shot)
	}
	if shot.Status == "image_saved" || shot.Status == "video_saved" || shot.Status == "audio_saved" {
		usage := s.usage(p, shot, m)
		if e = s.Repo.Store.SettleReservation(ctx, shot.ReservationID, usage); e != nil {
			return e
		}
		_, e = s.workerUpdate(ctx, p, func(v *Project) {
			ss := &v.Shots[index]
			charge := usage.CreditsMicro
			ss.ChargedMicro += charge
			v.ChargedMicro += charge
			ss.clearPending()
			if shot.Status == "image_saved" {
				ss.Status = "image_ready"
				if isDirect {
					ss.OutputAssetID = ss.ImageAssetID
					ss.Status = "succeeded"
				}
			} else {
				ss.Status = "succeeded"
			}
		})
		return e
	}
	if shot.Status == "image_generated" {
		if pricedSeedreamImage(m) || nanoBanana3(m) {
			return s.saveImageOutputs(ctx, p, index, shot, m)
		}
		// 生图返回 URL 已代表供应商完成；下载失败仅重试落盘，成功保存后再结算，不能重复生成。
		a, err := s.storeImageOutput(ctx, p.TeamID, shot.ResultURL)
		if err != nil {
			if update(func(v *Shot) { v.Error = "result_download_failed" }) == nil {
				return ErrConflict
			}
			return nil
		}
		if update(func(v *Shot) { v.ImageAssetID = a.ID; v.Status = "image_saved"; v.Error = "" }) == nil {
			return ErrConflict
		}
		return nil
	}
	if shot.Status == "video_ready" && shot.ResultURL != "" {
		// 已观察到成功的 task 不应再依赖供应商查询；先保存 URL 后直接重试媒体下载。
		return downloadVideo(m, shot.ResultURL)
	}
	provider, e := s.Provider(ctx, m)
	if e == nil && needsSubmission && directRequest.PortraitKey != "" {
		uri, err := s.resolvePortrait(ctx, p.TeamID, m, directRequest.PortraitKey)
		if err != nil || !s.Portraits.permitsProvider(provider) {
			return s.failVideoReference(ctx, p, index, shot, ErrPortrait.Error())
		}
		directRequest.portraitURI = uri
	}
	if e != nil {
		return e
	}
	if shot.Status == "image_running" {
		return s.pollImage(ctx, p, index, shot, provider, m, directRequest)
	}
	if shot.Status == "video_running" || shot.Status == "video_ready" {
		magi := isToAPIsMagi(m)
		if magi {
			if shot.VideoNextQueryAt.After(time.Now()) {
				return nil
			}
			if update(func(v *Shot) { v.VideoNextQueryAt = nextProviderQueryAt(time.Now()) }) == nil {
				return ErrConflict
			}
		}
		result, e := provider.Query(ctx, shot.VideoTaskID)
		if e != nil {
			if e.Error() == "provider_http_401" || e.Error() == "provider_http_403" || e.Error() == "provider_http_404" {
				_, err := s.workerUpdate(ctx, p, func(v *Project) {
					v.Status = "reconciliation_required"
					v.Error = "provider_query_requires_reconciliation"
					v.Shots[index].Status = "reconciliation_required"
					v.Shots[index].Error = "provider_query_requires_reconciliation"
					recordProviderDiagnostic(v, index, "video_query", providerDiagnosticFrom(e))
				})
				return err
			}
			if _, err := s.workerUpdate(ctx, p, func(v *Project) {
				v.Shots[index].Error = "provider_query_retrying"
				var upstream *providerHTTPError
				if magi && errors.As(e, &upstream) && upstream.status == 429 && upstream.retryAfterAt.After(v.Shots[index].VideoNextQueryAt) {
					v.Shots[index].VideoNextQueryAt = upstream.retryAfterAt
				}
				recordProviderDiagnostic(v, index, "video_query", providerDiagnosticFrom(e))
			}); err != nil {
				return ErrConflict
			}
			return nil
		}
		if magi && result.BillingStatus == "refunded" {
			result.Status = "failed"
		}
		switch result.Status {
		case "queued", "running":
			return nil
		case "failed", "cancelled", "expired":
			if e = s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); e != nil {
				return e
			}
			if _, err := s.workerUpdate(ctx, p, func(v *Project) {
				shot := &v.Shots[index]
				shot.Status = "failed"
				shot.Error = "provider_" + result.Status
				shot.ProviderError = sanitizeProviderError(result.Error.Code)
				recordProviderDiagnostic(v, index, "video_query", result.Error.Diagnostic)
				shot.clearPending()
			}); err != nil {
				return ErrConflict
			}
			return nil
		case "succeeded":
			var outputSeconds int64
			if magi {
				// MAGI-2 的生成与结算状态独立，待确认扣费时继续查同一个任务。
				if result.BillingStatus == "pending" {
					return nil
				}
				outputSeconds = result.Usage.OutputSeconds
				if result.BillingStatus != "settled" || result.Usage.ChargeType != "per_second" || !validVerifiedVideoOutputSeconds(m, outputSeconds) {
					_, err := s.workerUpdate(ctx, p, func(v *Project) {
						v.Status, v.Error = "reconciliation_required", "provider_usage_missing"
						ss := &v.Shots[index]
						ss.ResultURL, ss.LastFrameResultURL = result.Content.VideoURL, result.Content.LastFrameURL
						ss.Status, ss.Error = v.Status, v.Error
					})
					return err
				}
			} else if m.IsTokonSeedance25Flash() && usesVerifiedVideoOutputSeconds(m) && validVerifiedVideoOutputSeconds(m, result.Duration) {
				outputSeconds = result.Duration
			}
			rate, costRate, tokenBilling := mediaVideoTokenRates(p, m)
			tokenBilling = tokenBilling && m.Kind == "video"
			// ToAPIs Seedance 2.5 的销售口径是 total_tokens；Ark 旧参考模型仍沿用 completion_tokens。
			tokens := resultUsageTokens(result, tokenBilling && m.Adapter == "toapis" && m.EffectiveBillingUnit() == BillingUnitToken)
			if tokens <= 0 {
				tokens = shot.ProviderUsageTokens
			}
			if tokenBilling && tokens <= 0 && (p.Canvas == nil || !ValidURL(result.Content.VideoURL)) {
				// 成功但供应商未返回 usage：不估算扣费，保留任务等待 root 补录 token。
				if _, err := s.workerUpdate(ctx, p, func(v *Project) {
					v.Status = "reconciliation_required"
					v.Error = "provider_usage_missing"
					v.Shots[index].ResultURL = result.Content.VideoURL
					v.Shots[index].Status = "reconciliation_required"
					v.Shots[index].Error = "provider_usage_missing"
				}); err != nil {
					return err
				}
				return nil
			}
			charge := int64(0)
			if tokenBilling {
				charge = videoTokenChargeMicro(tokens, rate)
			}
			if update(func(v *Shot) {
				v.ResultURL = result.Content.VideoURL
				v.LastFrameResultURL = result.Content.LastFrameURL
				v.UsagePending = tokenBilling && tokens <= 0
				v.ProviderUsageTokens = tokens
				if m.IsTokonHappyWan() {
					v.ProviderInputMilliseconds = tokonHappyWanMilliseconds(result.InputVideoDuration)
					v.ProviderOutputMilliseconds = tokonHappyWanMilliseconds(result.OutputVideoDuration)
				}
				if outputSeconds > 0 {
					v.ProviderOutputSeconds = outputSeconds
				}
				v.TokenChargeMicro = charge
				v.TokenRateMicroPerMillion = rate
				v.TokenCostMicroPerMillion = costRate
				v.Status = "video_ready"
				v.Error = ""
			}) == nil {
				return ErrConflict
			}
			return downloadVideo(m, result.Content.VideoURL)
		default:
			if update(func(v *Shot) { v.Error = "provider_status_unknown" }) == nil {
				return ErrConflict
			}
			return nil
		}
	}
	if !needsSubmission {
		return fmt.Errorf("invalid_shot_state")
	}
	imageID := shot.Plan.AssetID
	if shot.ImageAssetID != "" {
		imageID = shot.ImageAssetID
	}
	var imageURLs []string
	if kind == "image" {
		var ids []string
		if isDirect {
			ids = directRequest.AssetIDs
		} else if imageID != "" {
			ids = []string{imageID}
		}
		layers := directRequest.ImageOptions != nil && directRequest.ImageOptions.LayerDecomposition
		imageURLs, e = s.imageReferenceURLs(ctx, p.TeamID, m, ids, layers)
		if errors.Is(e, ErrAssetNotFound) || errors.Is(e, ErrInvalid) {
			return s.failVideoReference(ctx, p, index, shot, "canvas_reference_asset_invalid")
		}
		if errors.Is(e, errSeedreamReference) {
			return s.failVideoReference(ctx, p, index, shot, "reference_asset_not_ready")
		}
		if e != nil {
			return e
		}
	}
	var replacementImageIDs []string
	submissionBrief := p.Brief
	if kind == "video" && globalReferences {
		// 图片优先必须发送该段冻结子集；全局集合会超过单段上限并污染镜头职责。
		if p.Brief.ImageAnalysisFirst {
			submissionBrief = storyShotBrief(p.Brief, shot.Plan)
		}
		replacementImageIDs = uniqueReferenceImageIDs(videoProductAssetIDs(submissionBrief))
	} else if kind == "video" && isWholeVideoReferenceExecution(p) {
		replacementImageIDs = wholeReferenceImageIDs(p, shot)
		if m.VideoReference == nil || len(replacementImageIDs) == 0 || len(replacementImageIDs) > m.VideoReference.MaxImages {
			return s.failVideoReference(ctx, p, index, shot, "video_reference_unsupported")
		}
	}
	if kind == "video" && m.Adapter == tokenEasyAdapter {
		request := CanvasRequest{Kind: "video", Resolution: p.Brief.Resolution, AspectRatio: p.Brief.AspectRatio, Duration: submissionPlan.Duration}
		images, videos, audios := 1, 0, 0
		if referenceVideoURL != "" {
			videos = 1
		}
		if referenceAudioURL != "" {
			audios = 1
		}
		if isDirect {
			request = directRequest
			images, videos, audios = len(request.AssetIDs), len(request.VideoReferences), len(request.AudioAssetIDs)
		} else if p.Brief.ImageAnalysisFirst && shot.Plan.Creative != nil && shot.Plan.Creative.Source == "generated" {
			images = 0
		} else if replacementImageIDs != nil || videos > 0 {
			request.ReferenceMode = submissionBrief.ReferenceMode
			if replacementImageIDs != nil {
				images = len(replacementImageIDs)
			}
			if videos > 0 {
				request.ReferenceMode = "multimodal"
			}
		}
		if validateTokenEasyCanvasInput(m, request, images, videos, audios) != nil {
			// 已冻结制作单也要在扣费准入前拒绝确定不支持的请求，避免挂入未知结果核对。
			return s.failVideoReference(ctx, p, index, shot, "provider_input_unsupported")
		}
	}
	if isToAPIsMagi(m) && kind == "video" {
		request := CanvasRequest{Prompt: submissionPlan.Prompt, Resolution: p.Brief.Resolution, AspectRatio: p.Brief.AspectRatio, Duration: submissionPlan.Duration}
		imageCount := 1
		videoCount, audioCount := 0, 0
		if referenceVideoURL != "" {
			videoCount = 1
		}
		if referenceAudioURL != "" {
			audioCount = 1
		}
		if isDirect {
			request = directRequest
			imageCount, videoCount, audioCount = len(request.AssetIDs), len(request.VideoReferences), len(request.AudioAssetIDs)
		} else if p.Brief.ImageAnalysisFirst && shot.Plan.Creative != nil && shot.Plan.Creative.Source == "generated" {
			imageCount, videoCount, audioCount = 0, 0, 0
		} else if replacementImageIDs != nil {
			imageCount = len(replacementImageIDs)
			if globalReferences || videoCount > 0 {
				request.ReferenceMode = "multimodal"
			}
		}
		if validateMagiInput(m, request, imageCount, videoCount, audioCount) != nil {
			return s.failVideoReference(ctx, p, index, shot, "provider_input_unsupported")
		}
	}
	amount := imageTaskQuote(m, len(imageURLs))

	if seedream55Model(m) {
		request := directRequest
		inputs := len(request.AssetIDs)
		if !isDirect {
			request = CanvasRequest{Resolution: "2K", AspectRatio: p.Brief.AspectRatio}
			inputs = 0
			if shot.Plan.AssetID != "" {
				inputs = 1
			}
		}
		amount = seedream55Quote(m, request, inputs)
	}
	if kind == "video" {
		resolution, aspectRatio := p.Brief.Resolution, p.Brief.AspectRatio
		if isDirect {
			resolution, aspectRatio = directRequest.Resolution, directRequest.AspectRatio
		}
		amount = mediaVideoQuoteMicro(m, resolution, aspectRatio, shot.Plan.Duration)
		if videoReferenceRequested(p) {
			videoModel, findErr := FindModel(p.Models, modelID, "video")
			if findErr != nil || videoModel.VideoReference == nil {
				return s.failVideoReference(ctx, p, index, shot, "video_reference_unsupported")
			}
			amount = mediaVideoReferenceQuoteMicro(videoModel, videoModel.VideoReference, resolution, aspectRatio, shot.Plan.Duration)
		}
	}
	if p.isQuotedGeneration() {
		// 批次上限在受理时根据实际参考图数量确定，不能套用旧型号按允许最大图数计算的目录基础价。
		if kind == "audio" || pricedSeedreamImage(m) {
			amount = shot.QuoteMicro
		}
		if amount <= 0 || amount > shot.QuoteMicro {
			return s.failVideoReference(ctx, p, index, shot, "generation_quote_changed")
		}
		amount = shot.QuoteMicro
	}
	if shot.ReservationID == "" {
		shot.ReservationID = uuid.NewString()
		shot.PendingChargeMicro = amount
		shot.Stage = kind
		if update(func(v *Shot) {
			v.ReservationID = shot.ReservationID
			v.PendingChargeMicro = amount
			v.ReservedMicro = 0
			v.Stage = kind
		}) == nil {
			return ErrConflict
		}
	}
	// 请求身份和锁定售价必须可恢复，但进行中的生成不再占用账户余额。
	amount = shot.pendingCharge()
	r, e := s.Repo.Store.AdmitUsage(ctx, store.ReserveQuotaInput{HeldByTask: true, ID: shot.ReservationID, UserID: p.UserID, TeamID: p.TeamID, RequestID: "media:" + shot.ReservationID, Micro: amount, TTL: 24 * time.Hour, CreatedAt: time.Now(), BillingBindingID: p.BillingBindingID, DeviceTokenID: p.BillingDeviceID})
	if e != nil {
		return e
	}
	if r == store.ReserveDenied || r == store.ReserveDeniedBudget || r == store.ReserveDeniedInactive {
		reason := "insufficient_credits"
		if r == store.ReserveDeniedBudget {
			reason = "budget_exhausted"
		} else if r == store.ReserveDeniedInactive {
			reason = "team_inactive"
		}
		if update(func(v *Shot) {
			v.Status = "failed"
			v.Error = reason
			v.clearPending()
		}) == nil {
			return ErrConflict
		}
		return nil
	}
	if r != store.ReserveReserved && r != store.ReserveDuplicate {
		return fmt.Errorf("unknown media usage admission result: %s", r)
	}
	if update(func(v *Shot) { v.Status = kind + "_submitting" }) == nil {
		return ErrConflict
	}
	latest, e := s.Repo.Get(ctx, p.TeamID, p.ID)
	if e != nil {
		return e
	}
	if latest.CancelRequested {
		if e = s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); e != nil {
			return e
		}
		_, e = s.workerUpdate(ctx, p, func(v *Project) {
			v.Status = "cancelled"
			v.Shots[index].Status = "pending"
			v.Shots[index].clearPending()
		})
		return e
	}
	if kind == "audio" && p.isQuotedGeneration() {
		return s.submitBatchAudio(ctx, p, index, shot, m, provider)
	}
	if kind == "image" {
		var submission ProviderImageSubmission
		var e error
		if isDirect {
			submission, e = provider.SubmitCanvasImage(ctx, m, directRequest, imageURLs)
		} else {
			image := ""
			if len(imageURLs) > 0 {
				image = imageURLs[0]
			}
			submission, e = provider.SubmitImage(ctx, m, shot.Plan.ImagePrompt, image, p.Brief.AspectRatio)
		}
		if e != nil {
			return s.submissionFailure(ctx, p, index, shot, e)
		}
		if update(func(v *Shot) {
			if submission.TaskID != "" {
				v.ImageTaskID, v.Status = submission.TaskID, "image_running"
				v.ImageNextQueryAt = nextProviderQueryAt(time.Now())
			} else {
				v.ResultURL, v.Status = submission.URL, "image_generated"
			}
			if len(submission.Outputs) > 0 {
				v.ImageOutputs = submission.Outputs
				v.ImageInputCount = submission.InputImages
				v.ImageChargeMicro, v.ImageCostMicro = seedreamImageCharges(m, submission)
			}
		}) == nil {
			return ErrConflict
		}
		return nil
	}
	var id string
	if isDirect {
		images := []string{}
		for _, id := range directRequest.AssetIDs {
			images = append(images, s.Blobs.URL(p.TeamID, id))
		}
		if isCanvasMultimodal(p) {
			videos, audios := []string{}, []string{}
			for _, assetID := range shot.CanvasVideoAssetIDs {
				videos = append(videos, s.Blobs.URL(p.TeamID, assetID))
			}
			for _, assetID := range directRequest.AudioAssetIDs {
				audios = append(audios, s.Blobs.URL(p.TeamID, assetID))
			}
			id, e = provider.CanvasMultimodalVideo(ctx, m, directRequest, images, videos, audios)
		} else if referenceVideoURL != "" {
			id, e = provider.CanvasVideo(ctx, m, directRequest, images, referenceVideoURL)
		} else {
			id, e = provider.CanvasVideo(ctx, m, directRequest, images)
		}
	} else if p.Brief.ImageAnalysisFirst && shot.Plan.Creative != nil && shot.Plan.Creative.Source == "generated" {
		request := CanvasRequest{Kind: "video", Prompt: submissionPlan.Prompt, Resolution: p.Brief.Resolution, AspectRatio: p.Brief.AspectRatio, Duration: submissionPlan.Duration}
		if m.GenerateAudio {
			nativeAudio := true
			request.GenerateAudio = &nativeAudio
		}
		id, e = provider.CanvasVideo(ctx, m, request, nil)
	} else if replacementImageIDs != nil {
		images := make([]string, 0, len(replacementImageIDs))
		for _, assetID := range replacementImageIDs {
			images = append(images, s.Blobs.URL(p.TeamID, assetID))
		}
		id, e = provider.SubmitWithReferenceImages(ctx, m, submissionBrief, submissionPlan, images, referenceVideoURL, referenceAudioURL)
	} else {
		image := ""
		if imageID != "" {
			image = s.Blobs.URL(p.TeamID, imageID)
		}
		id, e = provider.SubmitWithReference(ctx, m, p.Brief, submissionPlan, image, referenceVideoURL)
	}
	if e != nil {
		return s.submissionFailure(ctx, p, index, shot, e)
	}
	if update(func(v *Shot) {
		v.VideoTaskID, v.Status = id, "video_running"
		if isToAPIsMagi(m) {
			v.VideoNextQueryAt = nextProviderQueryAt(time.Now())
		}
	}) == nil {
		return ErrConflict
	}
	return nil
}

func resultUsageTokens(result ProviderResult, totalOnly bool) int64 {
	if totalOnly {
		return result.Usage.TotalTokens
	}
	if result.Usage.CompletionTokens > 0 {
		return result.Usage.CompletionTokens
	}
	return result.Usage.TotalTokens
}

func videoReferenceRequested(p *Project) bool {
	return (p.Canvas != nil && len(p.Canvas.VideoReferences) > 0) || p.Brief.GenerationMode == "video_reference"
}

func isWholeVideoReferenceExecution(p *Project) bool {
	if p.Canvas != nil || p.Brief.Mode != "replicate" || p.Brief.GenerationMode != "video_reference" || len(p.Shots) == 0 || p.Plan == nil || p.Brief.ReferenceDurationSeconds <= 0 {
		return false
	}
	end := 0.0
	for _, shot := range p.Shots {
		if math.Abs(shot.Plan.SourceStart-end) > .001 || shot.Plan.SourceEnd <= shot.Plan.SourceStart {
			return false
		}
		end = shot.Plan.SourceEnd
	}
	return math.Abs(end-p.Brief.ReferenceDurationSeconds) <= .001
}

func wholeReferenceImageIDs(p *Project, shot Shot) []string {
	if p.Brief.ReferenceMode == "multimodal" {
		// 全局图片参考独立于镜头首帧；每段复用制作单冻结顺序，不借用后续镜头绑定。
		return uniqueReferenceImageIDs(p.Brief.AssetIDs)
	}
	if shot.ImageAssetID != "" {
		return []string{shot.ImageAssetID}
	}
	// 执行段只存首张替换图；其余身份参考由该段内已审阅方案按首次出现顺序提供。
	// 旧逐镜执行不走此分支，避免恢复排队任务时改变已冻结的供应商输入。
	images := []string{}
	seen := map[string]bool{}
	if p.Plan != nil {
		for _, plan := range p.Plan.Shots {
			if plan.SourceStart < shot.Plan.SourceStart-.001 || plan.SourceEnd > shot.Plan.SourceEnd+.001 {
				continue
			}
			if plan.AssetID != "" && !seen[plan.AssetID] {
				seen[plan.AssetID] = true
				images = append(images, plan.AssetID)
			}
		}
	}
	return images
}

func (s *Service) failVideoReference(ctx context.Context, p *Project, index int, shot Shot, reason string) error {
	if shot.ReservationID != "" {
		if err := s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); err != nil {
			return err
		}
	}
	_, err := s.workerUpdate(ctx, p, func(v *Project) {
		v.Status = "failed"
		// 配音请求期间可能已取消；迟到错误只记录核对事实，不能覆盖用户的取消终态。
		if v.CancelRequested {
			v.Status = "cancelled"
		}
		v.Error = reason
		v.Shots[index].Status = "failed"
		v.Shots[index].Error = reason
		v.Shots[index].clearPending()
	})
	return err
}
func (s *Service) unknown(ctx context.Context, p *Project, i int) error {
	_, e := s.workerUpdate(ctx, p, func(v *Project) {
		v.Status = "reconciliation_required"
		v.Error = "provider_submission_unknown"
		v.Shots[i].Status = "reconciliation_required"
	})
	return e
}

// 上游明确拒绝才关闭身份；超时与 5xx 无法证明未受理，保留身份与锁价核对但不占余额。
func (s *Service) submissionFailure(ctx context.Context, p *Project, index int, shot Shot, cause error) error {
	// 音频原先沿用了视频阶段名，导致运维无法区分同步音频与视频提交异常。
	stage := "video_submit"
	if shot.Stage == "image" || shot.Stage == "audio" {
		stage = shot.Stage + "_submit"
	}
	switch cause.Error() {
	case "provider_http_400", "provider_http_401", "provider_http_402", "provider_http_403", "provider_http_404", "provider_http_413", "provider_http_422", "provider_http_429":
		if e := s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); e != nil {
			return e
		}
		_, e := s.workerUpdate(ctx, p, func(v *Project) {
			ss := &v.Shots[index]
			ss.Status = "failed"
			ss.Error = "provider_rejected"
			ss.ProviderError = providerErrorFrom(cause)
			recordProviderDiagnostic(v, index, stage, providerDiagnosticFrom(cause))
			ss.clearPending()
		})
		return e
	}
	_, err := s.workerUpdate(ctx, p, func(v *Project) {
		v.Status, v.Error = "reconciliation_required", "provider_submission_unknown"
		v.Shots[index].Status = "reconciliation_required"
		recordProviderDiagnostic(v, index, stage, providerDiagnosticFrom(cause))
	})
	return err
}

func isCanvasMultimodal(p *Project) bool {
	request, direct := directGenerationRequest(*p)
	return direct && request.ReferenceMode == "multimodal"
}
