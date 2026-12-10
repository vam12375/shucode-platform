package media

import (
	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const (
	tokonSeedream50Group = "Tokon 7折Seedream"
	tokonSeedream55Group = "Tokon 8.5折Seedream 5.5"
)

func TokonSeedreamGroup(upstreamModel string) string {
	switch upstreamModel {
	case tokonSeedreamFlashModel, tokonSeedreamProModel:
		return tokonSeedream50Group
	case tokonSeedream55Model:
		return tokonSeedream55Group
	default:
		return ""
	}
}

func validTokonSeedreamModel(m Model) bool {
	return m.Kind == "image" && m.Adapter == "ark" && TokonSeedreamGroup(m.UpstreamModel) != "" &&
		len(m.Routes) == 0 && len(m.Durations) == 0 && m.MinDuration == 0 && m.MaxDuration == 0
}

func TokonSeedreamProviderMatches(m Model, provider *store.UpstreamProviderRecord) bool {
	if m.TokonSeedream {
		return validTokonSeedreamModel(m) && provider != nil && upstreamurl.IsTokonBase(provider.BaseURL) &&
			provider.Name == TokonSeedreamGroup(m.UpstreamModel)
	}
	if provider == nil {
		return true
	}
	// 同款型号可直接使用火山方舟。中转渠道只能供本组显式标记的模型使用，避免串用凭据或误用原站计费。
	return provider.Name != tokonSeedream50Group && provider.Name != tokonSeedream55Group &&
		(!upstreamurl.IsTokonBase(provider.BaseURL) || TokonSeedreamGroup(m.UpstreamModel) == "")
}

func TokonSeedreamProviderAvailable(m Model, provider *store.UpstreamProviderRecord) bool {
	return TokonSeedreamProviderMatches(m, provider) &&
		(!m.TokonSeedream || provider != nil && provider.Enabled && provider.APIKeyCiphertext != "")
}
