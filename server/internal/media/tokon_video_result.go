package media

import (
	"context"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/upstreamurl"
)

const (
	tokonSeedance25FlashModel = "seedance-2.5-flash"
	tokonSeedance26Model      = "doubao-seedance-2-6"
	tokonSeedance26FlashModel = "doubao-seedance-2-6-flash"
)

func (m Model) IsTokonSeedance25Flash() bool {
	return m.UpstreamModel == tokonSeedance25FlashModel
}

func tokonSeedance26(upstream string) bool {
	return upstream == tokonSeedance26Model || upstream == tokonSeedance26FlashModel
}

// 这些无日期别名仅由 Tokon 提供，提交、轮询和下载必须使用同一渠道。
func (m Model) RequiresTokonSeedance() bool {
	return m.IsTokonSeedance25Flash() || tokonSeedance26(m.UpstreamModel)
}

func TokonSeedanceProviderAvailable(provider *store.UpstreamProviderRecord) bool {
	return provider != nil && provider.Enabled && provider.APIKeyCiphertext != "" && upstreamurl.IsTokonBase(provider.BaseURL)
}

func (p Project) pendingTokonFlashUsage() (int, Model) {
	if p.Status != "reconciliation_required" || p.Error != "provider_usage_missing" {
		return -1, Model{}
	}
	modelID := p.Brief.VideoModel
	if request, ok := directGenerationRequest(p); ok {
		if request.Kind != "video" {
			return -1, Model{}
		}
		modelID = request.ModelID
	}
	model, err := FindModel(p.Models, modelID, "video")
	if err != nil || model.Adapter != "ark" || !model.IsTokonSeedance25Flash() || model.EffectiveBillingUnit() != BillingUnitSecond {
		return -1, Model{}
	}
	for i, shot := range p.Shots {
		if shot.Status == "succeeded" {
			continue
		}
		// 原任务成功后，旧版可能在下载前或归档后停住。必须保留原准入身份，不能再发生成请求。
		if shot.Status == "reconciliation_required" && shot.Error == p.Error && shot.Stage == "video" &&
			shot.ReservationID != "" && providerTaskID(shot.VideoTaskID) != "" && ValidURL(shot.ResultURL) &&
			shot.ProviderOutputSeconds == 0 && !shot.UsagePending {
			return i, model
		}
		break
	}
	return -1, Model{}
}

func measuredTokonOutputSeconds(model Model, requested int, metadata ReferenceMetadata) int64 {
	// Flash 的视频可能多出数帧，音轨又会拉长容器。只有成片覆盖了原定整秒，
	// 且多出的部分不超过 250ms 才接受正向尾差。短片和其他秒数仍按原 100ms 规则核定。
	const maxTail = 0.25
	measure := func(duration float64) int64 {
		if !finitePositive(duration) {
			return 0
		}
		seconds := math.Round(duration)
		if !validVerifiedVideoOutputSeconds(model, int64(seconds)) {
			return 0
		}
		if durationMatches(duration, seconds) {
			return int64(seconds)
		}
		// 超出旧容差时必须有独立的视频轨时长佐证，仅凭音轨或容器不可放宽。
		if finitePositive(metadata.VideoDurationSeconds) && seconds == float64(requested) && duration >= seconds && duration <= seconds+maxTail {
			return int64(seconds)
		}
		return 0
	}
	seconds := measure(metadata.DurationSeconds)
	if metadata.VideoDurationSeconds != 0 && measure(metadata.VideoDurationSeconds) != seconds {
		// 不能把音轨补足的容器时长当作实际视频时长。
		return 0
	}
	return seconds
}

func (s *Service) probeVideoOutput(ctx context.Context, team, id string) ReferenceMetadata {
	probe := s.ReferenceProbe
	if probe == nil {
		probe = ProbeReference
	}
	metadata, err := probe(ctx, s.Blobs.Path(team, id))
	if err != nil {
		return ReferenceMetadata{}
	}
	return metadata
}

func (s *Service) archivedTokonSeconds(ctx context.Context, team string, shot Shot, model Model) (int64, error) {
	if _, err := uuid.Parse(shot.OutputAssetID); err != nil {
		return 0, nil
	}
	assets, err := s.Repo.Assets(ctx, team)
	if err != nil {
		return 0, err
	}
	for _, a := range assets {
		if a.ID != shot.OutputAssetID || a.Kind != "video" || a.Internal || !validSourceChecksum(a.Checksum) {
			continue
		}
		// 已归档的核对只能使用该任务的原文件。缺失或变更时保留核对，不换片、不重提。
		if checksum, err := checksumFile(s.Blobs.Path(team, a.ID)); err != nil || checksum != a.Checksum {
			return 0, nil
		}
		return measuredTokonOutputSeconds(model, shot.Plan.Duration, s.probeVideoOutput(ctx, team, a.ID)), nil
	}
	return 0, nil
}

func (s *Service) storeVideoOutput(ctx context.Context, team, rawURL, taskID string, model Model) (Asset, ReferenceMetadata, error) {
	fetch := s.Blobs.Client.Do
	// Tokon 的视频内容地址只标识任务，匿名读取会返回 401。普通签名地址可独立下载，不依赖渠道继续可用。
	if (model.Adapter == "ark" || model.Adapter == "" || model.IsTokonHappyWan()) && providerTaskID(taskID) != "" && rawURL == upstreamurl.TokonOrigin+"/v1/videos/"+taskID+"/content" {
		provider, err := s.Provider(ctx, model)
		if err != nil {
			return Asset{}, ReferenceMetadata{}, err
		}
		if upstreamurl.IsTokonBase(provider.BaseURL) {
			fetch = func(req *http.Request) (*http.Response, error) {
				return provider.fetchTokonVideoContent(req, tokonVideoCDNClient)
			}
		}
	}
	a, err := s.Blobs.downloadWithID(ctx, team, uuid.NewString(), rawURL, "video", fetch)
	if err != nil {
		return Asset{}, ReferenceMetadata{}, err
	}
	metadata := s.probeVideoOutput(ctx, team, a.ID)
	a.DurationSeconds, a.Width, a.Height = metadata.DurationSeconds, metadata.Width, metadata.Height
	return a, metadata, s.Repo.AddAsset(ctx, team, a)
}

// 已验证的任务内容首跳使用渠道凭据。CDN 另建匿名请求，使用公网下载传输，避免复用可访问内网的渠道传输。
// 大视频（最高 512 MiB）下载不能套用 60s 总超时，单独放宽整包下载时限并在传输层约束响应头超时。
var tokonVideoCDNClient = newTokonVideoCDNClient()

func newTokonVideoCDNClient() *http.Client {
	client := NewReferenceHTTPClient(10 * time.Minute)
	if transport, ok := client.Transport.(*http.Transport); ok {
		transport.ResponseHeaderTimeout = 60 * time.Second
	}
	return client
}

func (p Provider) fetchTokonVideoContent(req *http.Request, cdnClient *http.Client) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+p.Key)
	resp, err := fetchWithoutRedirect(p.Client, req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		defer func() {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}()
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
