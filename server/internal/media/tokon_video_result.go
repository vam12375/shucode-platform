package media

import (
	"context"
	"net/http"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const tokonSeedance25FlashModel = "seedance-2.5-flash"

func (m Model) IsTokonSeedance25Flash() bool {
	return m.UpstreamModel == tokonSeedance25FlashModel
}

func TokonSeedance25FlashProviderAvailable(provider *store.UpstreamProviderRecord) bool {
	return provider != nil && provider.Enabled && provider.APIKeyCiphertext != "" && upstreamurl.IsTokonBase(provider.BaseURL)
}

func (p Project) legacyTokonFlashUsageShot() int {
	if p.Status != "reconciliation_required" || p.Error != "provider_usage_missing" {
		return -1
	}
	modelID := p.Brief.VideoModel
	if request, ok := directGenerationRequest(p); ok {
		if request.Kind != "video" {
			return -1
		}
		modelID = request.ModelID
	}
	model, err := FindModel(p.Models, modelID, "video")
	if err != nil || model.Adapter != "ark" || !model.IsTokonSeedance25Flash() || model.EffectiveBillingUnit() != BillingUnitSecond {
		return -1
	}
	for i, shot := range p.Shots {
		if shot.Status == "succeeded" {
			continue
		}
		// 旧版在下载前就因缺秒数阻塞；只恢复已确认成功且仍未保存的视频。
		if shot.Status == "reconciliation_required" && shot.Error == p.Error && shot.Stage == "video" &&
			shot.ReservationID != "" && providerTaskID(shot.VideoTaskID) != "" && ValidURL(shot.ResultURL) && shot.OutputAssetID == "" {
			return i
		}
		break
	}
	return -1
}

func (s *Service) storeVideoOutput(ctx context.Context, team, rawURL, taskID string, model Model) (Asset, error) {
	fetch := s.Blobs.Client.Do
	// Tokon 的视频内容地址只标识任务，匿名读取会返回 401。普通签名地址可独立下载，不依赖渠道继续可用。
	if (model.Adapter == "ark" || model.Adapter == "") && providerTaskID(taskID) != "" && rawURL == upstreamurl.TokonOrigin+"/v1/videos/"+taskID+"/content" {
		provider, err := s.Provider(ctx, model)
		if err != nil {
			return Asset{}, err
		}
		if upstreamurl.IsTokonBase(provider.BaseURL) {
			fetch = func(req *http.Request) (*http.Response, error) {
				return provider.fetchTokonVideoContent(req, tokonVideoCDNClient)
			}
		}
	}
	return s.storeOutput(ctx, team, rawURL, "video", fetch)
}

// 已验证的任务内容首跳使用渠道凭据。CDN 另建匿名请求，使用公网下载传输，避免复用可访问内网的渠道传输。
var tokonVideoCDNClient = NewReferenceHTTPClient(time.Minute)

func (p Provider) fetchTokonVideoContent(req *http.Request, cdnClient *http.Client) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+p.Key)
	resp, err := fetchWithoutRedirect(p.Client, req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		defer resp.Body.Close()
	default:
		return resp, nil
	}
	location, err := resp.Location()
	if err != nil || location.Scheme != "https" || location.Host == "" || location.User != nil {
		return nil, ErrInvalid
	}
	next, err := http.NewRequestWithContext(req.Context(), http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, err
	}
	return fetchWithoutRedirect(cdnClient, next)
}

func fetchWithoutRedirect(base *http.Client, req *http.Request) (*http.Response, error) {
	client := *base
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(req)
}
