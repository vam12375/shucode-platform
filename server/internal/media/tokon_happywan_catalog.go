package media

import (
	"strings"

	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const (
	tokonHappyWanAdapter            = "tokon-happywan"
	tokonHappyWanModel              = "happywan"
	tokonHappyWanSevenGroup         = "Tokon HappyWan七折"
	tokonHappyWanEightGroup         = "Tokon HappyWan八折"
	tokonHappyWanMaxDuration        = 45
	tokonHappyWanMaxReferenceImages = 50
)

func (m Model) IsTokonHappyWan() bool {
	return m.Adapter == tokonHappyWanAdapter
}

func tokonHappyWanGroup(m Model) string {
	if len(m.Resolutions) != 1 {
		return ""
	}
	resolution := m.Resolutions[0]
	switch resolution {
	case "480p", "720p", "1080p":
	default:
		return ""
	}
	switch m.ID {
	case "tokon-happywan-7-" + resolution:
		return tokonHappyWanSevenGroup
	case "tokon-happywan-8-" + resolution:
		return tokonHappyWanEightGroup
	}
	return ""
}

func validTokonHappyWanModel(m Model) bool {
	return m.Kind == "video" && m.UpstreamModel == tokonHappyWanModel && tokonHappyWanGroup(m) != "" &&
		m.EffectiveBillingUnit() == BillingUnitSecond && len(m.Routes) == 0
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
		(!upstreamurl.IsTokonBase(provider.BaseURL) || strings.TrimSpace(m.UpstreamModel) != tokonHappyWanModel)
}

func TokonHappyWanProviderAvailable(m Model, provider *store.UpstreamProviderRecord) bool {
	return TokonHappyWanProviderMatches(m, provider) &&
		(!m.IsTokonHappyWan() || provider.Enabled && provider.APIKeyCiphertext != "")
}
