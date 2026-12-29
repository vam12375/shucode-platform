package media

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type Reconciliation struct {
	AudioDurationMS    int64  `json:"audioDurationMs,omitempty"`
	Version            int64  `json:"version"`
	Shot               int    `json:"shot"`
	Outcome            string `json:"outcome"`
	Value              string `json:"value"`
	Tokens             int64  `json:"tokens,omitempty"`
	OutputSeconds      int64  `json:"outputSeconds,omitempty"`
	InputMilliseconds  *int64 `json:"inputMilliseconds,omitempty"`
	OutputMilliseconds int64  `json:"outputMilliseconds,omitempty"`
	Reason             string `json:"reason"`
}

func usesVerifiedVideoOutputSeconds(m Model) bool {
	return isToAPIsMagi(m) || m.IsTokonHappyWan() || m.IsTokonSeedance25Flash() && m.EffectiveBillingUnit() == BillingUnitSecond
}

func validVerifiedVideoOutputSeconds(m Model, seconds int64) bool {
	if isToAPIsMagi(m) {
		return validMagiSeconds(seconds)
	}
	minimum, maximum, ok := SeedanceDurationRange(m)
	return ok && seconds >= int64(minimum) && seconds <= int64(maximum)
}

// 核对先持有 CAS lease 再关闭身份；进程中断后同一核对可重试，不能与 worker 并发提交。
func (s *Service) Reconcile(ctx context.Context, team, id string, r Reconciliation) (*Project, error) {
	if r.Version <= 0 || len(strings.TrimSpace(r.Reason)) < 5 || len(r.Reason) > 1000 {
		return nil, ErrInvalid
	}
	if r.Outcome == "narration_result" || r.Outcome == "narration_not_accepted" {
		return s.reconcileNarration(ctx, team, id, r)
	}
	p, err := s.Mutate(ctx, team, id, r.Version, func(p *Project) error {
		if p.LeaseUntil.After(time.Now()) || r.Shot < 0 || r.Shot >= len(p.Shots) {
			return ErrConflict
		}
		shot := &p.Shots[r.Shot]
		// 按成片秒数结算的任务必须核实供应商时长；旧画布流程只接受 Token 用量。
		modelID := p.Brief.VideoModel
		if directRequest, ok := directGenerationRequest(*p); ok {
			modelID = directRequest.ModelID
		}
		model, modelErr := FindModel(p.Models, modelID, "video")
		verifiedOutputSeconds := modelErr == nil && usesVerifiedVideoOutputSeconds(model)
		legacyUsage := p.legacyCanvasUsageShot() == r.Shot && !verifiedOutputSeconds
		if legacyUsage || (shot.UsagePending && shot.Status == "succeeded" && shot.OutputAssetID != "" && !verifiedOutputSeconds) {
			if r.Outcome != "video_usage" {
				return ErrConflict
			}
			if err := acceptCanvasVideoUsage(p, shot, r.Tokens); err != nil {
				return err
			}
			if legacyUsage {
				p.resumeLegacyCanvasVideo(r.Shot)
				return nil
			}
			p.LeaseOwner = s.WorkerID
			p.LeaseUntil = time.Now().Add(time.Minute)
			return nil
		}
		if p.Status != "reconciliation_required" || shot.Status != "reconciliation_required" {
			return ErrConflict
		}
		switch r.Outcome {
		case "not_accepted":
			if shot.Stage == "image" && shot.ImageTaskID != "" {
				for _, frozen := range p.Models {
					if nanoBanana3(frozen) {
						return ErrConflict
					}
				}
			}
			// 即便同步回执缺少请求 ID，已返回的原件或计量也不能按未受理零扣关闭。
			if shot.Stage == "audio" && (shot.AudioRequestID != "" || shot.AudioDurationMS > 0 || shot.ResultURL != "") {
				return ErrConflict
			}
		case "audio_result":
			if shot.Stage != "audio" || !p.isQuotedGeneration() || p.Agent.Kind != "audio" || shot.ReservationID == "" || r.AudioDurationMS <= 0 || r.AudioDurationMS > SeedAudioMaxDurationMS {
				return ErrInvalid
			}
			// 换址只修复下载，不能改写之前已经确认的计费时长。
			if shot.AudioDurationMS != 0 && shot.AudioDurationMS != r.AudioDurationMS {
				return ErrConflict
			}
			if r.Value != "" {
				shot.ResultURL = r.Value
			}
			if !ValidURL(shot.ResultURL) {
				return ErrInvalid
			}
			shot.Status, shot.Error, shot.AudioDurationMS = "audio_generated", "", r.AudioDurationMS
			p.Status, p.Error = "queued", ""
			return nil
		case "video_task":
			if shot.Stage != "video" || r.Value == "" || len(r.Value) > 300 || strings.ContainsAny(r.Value, "/?#") || r.Tokens < 0 {
				return ErrInvalid
			}
		case "video_usage":
			if shot.Stage != "video" || shot.VideoTaskID == "" {
				return ErrInvalid
			}
			if verifiedOutputSeconds {
				if model.IsTokonHappyWan() {
					if shot.Error != "provider_usage_missing" || shot.ReservationID == "" || !ValidURL(shot.ResultURL) ||
						r.InputMilliseconds == nil || !validHappyWanUsage(*p, model, *r.InputMilliseconds, r.OutputMilliseconds) ||
						r.OutputSeconds != 0 || r.Tokens != 0 {
						return ErrInvalid
					}
					if shot.ProviderInputMilliseconds != 0 && shot.ProviderInputMilliseconds != *r.InputMilliseconds ||
						shot.ProviderOutputMilliseconds != 0 && shot.ProviderOutputMilliseconds != r.OutputMilliseconds {
						return ErrConflict
					}
					shot.ProviderInputMilliseconds, shot.ProviderOutputMilliseconds = *r.InputMilliseconds, r.OutputMilliseconds
					shot.Status, shot.Error, p.Status, p.Error = "video_ready", "", "queued", ""
					return nil
				}
				if shot.Error != "provider_usage_missing" || shot.ReservationID == "" || !ValidURL(shot.ResultURL) ||
					!validVerifiedVideoOutputSeconds(model, r.OutputSeconds) || r.Tokens != 0 {
					return ErrInvalid
				}
				// 已有成功结果与核实秒数，原子恢复下载，避免重新依赖已确认的上游任务查询。
				shot.ProviderOutputSeconds, shot.Status, shot.Error = r.OutputSeconds, "video_ready", ""
				p.Status, p.Error = "queued", ""
				return nil
			}
			if r.OutputSeconds != 0 || r.Tokens <= 0 {
				return ErrInvalid
			}
		case "image_task":
			modelID := p.Brief.ImageModel
			if directRequest, ok := directGenerationRequest(*p); ok {
				modelID = directRequest.ModelID
			}
			model, modelErr := FindModel(p.Models, modelID, "image")
			if shot.Stage != "image" || modelErr != nil || nanoBanana3(model) && shot.ImageTaskID != "" && shot.ImageTaskID != r.Value || model.Adapter != "toapis" || validateToAPIsImageModel(model) != nil || providerTaskID(r.Value) == "" {
				return ErrInvalid
			}
		case "image_result":
			imageModelID := p.Brief.ImageModel
			if directRequest, ok := directGenerationRequest(*p); ok {
				imageModelID = directRequest.ModelID
			}
			imageModel, imageErr := FindModel(p.Models, imageModelID, "image")
			// 只补 URL 无法恢复中转计量，且会让已受理请求反复进入核对。
			if shot.Stage != "image" || !ValidURL(r.Value) || imageErr == nil && (imageModel.TokonSeedream || nanoBanana3(imageModel)) {
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
		p.LeaseOwner = s.WorkerID
		p.LeaseUntil = time.Now().Add(time.Minute)
		return nil
	})
	if err != nil {
		return nil, err
	}
	shot := p.Shots[r.Shot]
	if r.Outcome == "audio_result" {
		return p, nil
	}
	if r.Outcome == "video_usage" && (shot.Status == "video_ready" || p.Canvas != nil && shot.Status == "video_running") {
		// 历史待交付结果已由 CAS 写入真实用量，worker 按原保存、结算流程继续。
		return p, nil
	}
	if shot.UsagePending && shot.Status == "succeeded" {
		return s.settleCanvasVideoUsage(ctx, p, r.Shot)
	}
	if r.Outcome == "not_accepted" {
		if err = s.Repo.Store.ReleaseReservationByID(ctx, shot.ReservationID, time.Now()); err != nil {
			return nil, fmt.Errorf("reconciliation_release_pending")
		}
	}
	return s.workerUpdate(ctx, p, func(v *Project) {
		ss := &v.Shots[r.Shot]
		switch r.Outcome {
		case "not_accepted":
			ss.Status = "failed"
			ss.clearPending()
			ss.Error = "provider_not_accepted"
			v.Status = "failed"
			if v.CancelRequested {
				v.Status = "cancelled"
			}
		case "video_task":
			ss.VideoTaskID = r.Value
			if r.Tokens > 0 {
				ss.ProviderUsageTokens = r.Tokens
			}
			ss.Status = "video_running"
			v.Status = "queued"
		case "video_usage":
			ss.ProviderUsageTokens = r.Tokens
			ss.Status = "video_running"
			v.Status = "queued"
		case "image_result":
			ss.ResultURL = r.Value
			ss.Status = "image_generated"
			v.Status = "queued"
		case "image_task":
			ss.ImageTaskID = r.Value
			ss.ImageNextQueryAt = nextProviderQueryAt(time.Now())
			ss.Status = "image_running"
			v.Status = "queued"
		}
		v.Error = ""
		v.LeaseOwner = ""
		v.LeaseUntil = time.Time{}
	})
}
