package media

import (
	"slices"
	"strings"

	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const (
	tokonHappyWanAdapter            = "tokon-happywan"
	tokonHappyWanModel              = "happywan"
	tokonHappyWanPrimeModel         = "happywan-prime"
	tokonHappyWanSevenGroup         = "Tokon HappyWan七折"
	tokonHappyWanEightGroup         = "Tokon HappyWan八折"
	tokonHappyWanMaxDuration        = 45
	tokonHappyWanMaxReferenceImages = 50
)

func (m Model) IsTokonHappyWan() bool {
	return m.Adapter == tokonHappyWanAdapter
}

func isTokonHappyWanUpstream(name string) bool {
	return name == tokonHappyWanModel || name == tokonHappyWanPrimeModel
}

func tokonHappyWanGroup(m Model) string {
	if len(m.Resolutions) != 1 || !isTokonHappyWanUpstream(m.UpstreamModel) {
		return ""
	}
	resolution := m.Resolutions[0]
	switch resolution {
	case "480p", "720p", "1080p":
	default:
		return ""
	}
	switch m.ID {
	case "tokon-" + m.UpstreamModel + "-7-" + resolution:
		return tokonHappyWanSevenGroup
	case "tokon-" + m.UpstreamModel + "-8-" + resolution:
		return tokonHappyWanEightGroup
	}
	return ""
}

func validTokonHappyWanModel(m Model) bool {
	return m.Kind == "video" && tokonHappyWanGroup(m) != "" &&
		m.EffectiveBillingUnit() == BillingUnitSecond && len(m.Routes) == 0
}

func tokonHappyWanMinDuration(m Model) int {
	if tokonHappyWanGroup(m) == tokonHappyWanSevenGroup {
		return 4
	}
	return 2
}

func normalizeTokonHappyWanModel(m Model) Model {
	if !m.IsTokonHappyWan() {
		return m
	}
	minimum := tokonHappyWanMinDuration(m)
	if tokonHappyWanGroup(m) == tokonHappyWanSevenGroup {
		m.GenerateAudio = true
	}
	// 旧目录可能给七折配置了 2 秒起步。公开目录按分组收紧，保留管理员配置的其他边界。
	if m.MinDuration > 0 && m.MaxDuration >= minimum {
		m.MinDuration = max(m.MinDuration, minimum)
	}
	m.Durations = slices.DeleteFunc(slices.Clone(m.Durations), func(d int) bool { return d < minimum })
	return m
}

func IsTokonHappyWanProviderName(name string) bool {
	return name == tokonHappyWanSevenGroup || name == tokonHappyWanEightGroup
}

func IsTokonHappyWanProviderConfig(baseURL string, protocol store.UpstreamProtocol) bool {
	return upstreamurl.IsTokonBase(baseURL) && protocol == store.ProtocolOpenAIChatCompletions
}

func TokonHappyWanProviderMatches(m Model, provider *store.UpstreamProviderRecord) bool {
	if m.IsTokonHappyWan() {
		// 同一模型名在 Tokon 的分组由 Key 识别。按档位固定渠道，防止用另一组凭据执行冻结的报价。
		return validTokonHappyWanModel(m) && provider != nil && IsTokonHappyWanProviderConfig(provider.BaseURL, provider.Protocol) &&
			provider.Name == tokonHappyWanGroup(m)
	}
	if provider == nil {
		return true
	}
	return !IsTokonHappyWanProviderName(provider.Name) &&
		(!upstreamurl.IsTokonBase(provider.BaseURL) || !isTokonHappyWanUpstream(strings.TrimSpace(m.UpstreamModel)))
}

func TokonHappyWanProviderAvailable(m Model, provider *store.UpstreamProviderRecord) bool {
	if !TokonHappyWanProviderMatches(m, provider) {
		return false
	}
	if m.IsTokonHappyWan() {
		_, maximum, ok := m.DurationRange()
		return ok && maximum >= tokonHappyWanMinDuration(m) && provider.Enabled && provider.APIKeyCiphertext != ""
	}
	return true
}
