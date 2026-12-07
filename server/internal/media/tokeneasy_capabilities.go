package media

import (
	"fmt"
	"slices"
)

const (
	tokenEasyAdapter             = "tokeneasy"
	tokenEasyFlashUpstream       = "doubao-seedance-2-5-flash"
	tokenEasyMinDuration         = 4
	tokenEasyMaxDuration         = 30
	tokenEasyMaxReferenceImages  = 10
	tokenEasyMaxReferenceVideos  = 5
	tokenEasyMaxReferenceSeconds = 30
)

func tokenEasySeedanceModel(upstream string) bool {
	return upstream == tokenEasyFlashUpstream
}

func validateTokenEasyModel(m Model) error {
	if m.Kind != "video" || !tokenEasySeedanceModel(m.UpstreamModel) || m.EffectiveBillingUnit() != BillingUnitToken {
		return ErrInvalid
	}
	for _, resolution := range m.Resolutions {
		if resolution != "480p" && resolution != "720p" {
			return ErrInvalid
		}
	}
	if m.MinDuration != 0 || m.MaxDuration != 0 {
		if m.MinDuration < tokenEasyMinDuration || m.MaxDuration > tokenEasyMaxDuration || m.MinDuration > m.MaxDuration {
			return ErrInvalid
		}
	}
	for _, duration := range m.Durations {
		if duration < tokenEasyMinDuration || duration > tokenEasyMaxDuration {
			return ErrInvalid
		}
	}
	if c := m.VideoReference; c != nil && (c.MaxDurationSeconds < 2 || c.MaxDurationSeconds > tokenEasyMaxReferenceSeconds || c.MaxAudioSeconds != 0 || c.TokenPriceMicroPerMillion <= 0) {
		return ErrInvalid
	}
	return nil
}

func validateTokenEasyCanvasInput(m Model, r CanvasRequest, images, videos, audios int) error {
	if validateTokenEasyModel(m) != nil || !m.DurationSupported(r.Duration) || !slices.Contains(m.Resolutions, r.Resolution) || !slices.Contains(ModelAspectRatios(m), r.AspectRatio) {
		return ErrInvalid
	}
	if r.ReturnLastFrame != nil || audios > 0 || r.GenerateAudio != nil && !m.GenerateAudio {
		return ErrInvalid
	}
	switch r.ReferenceMode {
	case "multimodal":
		if images > tokenEasyMaxReferenceImages || videos > tokenEasyMaxReferenceVideos || images+videos > tokenEasyMaxReferenceImages+tokenEasyMaxReferenceVideos || videos > 0 && m.VideoReference == nil {
			return ErrInvalid
		}
	case "frames":
		// TokenEasy 文档只定义首帧角色，不能把尾帧或多模态素材降级为首帧。
		if images > 1 {
			return fmt.Errorf("video_reference_image_limit")
		}
		if videos > 0 {
			return fmt.Errorf("video_reference_unsupported")
		}
	case "":
		if videos > 0 {
			// 兼容未指定模式的旧版视频参考请求。
			if videos != 1 || m.VideoReference == nil || images < 1 || images > m.VideoReference.MaxImages {
				return ErrInvalid
			}
		} else if images > 1 {
			return fmt.Errorf("video_reference_image_limit")
		}
	default:
		return ErrInvalid
	}
	return nil
}
