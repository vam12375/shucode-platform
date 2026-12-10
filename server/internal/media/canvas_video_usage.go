package media

import (
	"context"
	"math"
	"time"
)

func (p Project) HasPendingVideoUsage() bool {
	for _, shot := range p.Shots {
		if shot.UsagePending && shot.Status == "succeeded" {
			return true
		}
	}
	return false
}

func (p Project) confirmedCanvasUsageShot() int {
	for i, shot := range p.Shots {
		if shot.UsagePending && shot.Status == "succeeded" && shot.ProviderUsageTokens > 0 {
			return i
		}
	}
	return -1
}

func (p Project) legacyCanvasUsageShot() int {
	if p.Canvas == nil || p.Canvas.Kind != "video" || p.Status != "reconciliation_required" || p.Error != "provider_usage_missing" {
		return -1
	}
	if model, err := FindModel(p.Models, p.Canvas.ModelID, "video"); err == nil && usesVerifiedVideoOutputSeconds(model) {
		return -1
	}
	for i, shot := range p.Shots {
		if shot.Status == "succeeded" {
			continue
		}
		if shot.Status == "reconciliation_required" && shot.Error == p.Error && shot.Stage == "video" && shot.ReservationID != "" && shot.VideoTaskID != "" && ValidURL(shot.ResultURL) {
			return i
		}
		break
	}
	return -1
}

// 旧版已收到成功链接，只因缺少用量停住。恢复原任务并保留同一准入身份。
func (p *Project) resumeLegacyCanvasVideo(index int) {
	shot := &p.Shots[index]
	shot.Status, shot.Error, shot.UsagePending = "video_ready", "", shot.ProviderUsageTokens <= 0
	if p.Canvas.ReturnLastFrame != nil && *p.Canvas.ReturnLastFrame && shot.LastFrameAssetID == "" && shot.LastFrameResultURL == "" {
		// 旧版本没有保留尾帧链接，只能查原任务补齐。
		shot.Status = "video_running"
	}
	p.Status, p.Error = "running", ""
}

func acceptCanvasVideoUsage(p *Project, shot *Shot, tokens int64) error {
	if p.Canvas == nil || shot.ReservationID == "" || shot.VideoTaskID == "" || tokens <= 0 {
		return ErrInvalid
	}
	if shot.ProviderUsageTokens > 0 && shot.ProviderUsageTokens != tokens {
		return ErrConflict
	}
	model, err := FindModel(p.Models, p.Canvas.ModelID, "video")
	if err != nil {
		return err
	}
	price, cost, ok := mediaVideoTokenRates(p, model)
	// 费率来自受理时的冻结快照；校验乘法与向上取整的中间值，避免异常补录金额溢出。
	if !ok || tokens > (math.MaxInt64-999999)/max(price, cost) {
		return ErrInvalid
	}
	shot.ProviderUsageTokens = tokens
	shot.TokenRateMicroPerMillion, shot.TokenCostMicroPerMillion = price, cost
	shot.TokenChargeMicro = videoTokenChargeMicro(tokens, price)
	return nil
}

func (s *Service) settleCanvasVideoUsage(ctx context.Context, p *Project, index int) (*Project, error) {
	shot := p.Shots[index]
	model, err := FindModel(p.Models, p.Canvas.ModelID, "video")
	if err != nil {
		return nil, err
	}
	if shot.ProviderID != "" {
		model.ProviderID = shot.ProviderID
	}
	usage := s.usage(p, shot, model)
	if err = s.Repo.Store.SettleReservation(ctx, shot.ReservationID, usage); err != nil {
		return nil, err
	}
	return s.workerUpdate(ctx, p, func(v *Project) {
		current := &v.Shots[index]
		if !current.UsagePending || current.ReservationID != shot.ReservationID {
			return
		}
		current.ChargedMicro += usage.CreditsMicro
		v.ChargedMicro += usage.CreditsMicro
		current.clearPending()
		v.LeaseOwner, v.LeaseUntil = "", time.Time{}
	})
}
