package media

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const BatchAudioKey = "media:batch-audio:v1"

type BatchAudioConfig struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	ProviderID          string `json:"providerId"`
	UpstreamModel       string `json:"upstreamModel"`
	PriceMicroPerSecond int64  `json:"priceMicroPerSecond"`
	CostMicroPerSecond  int64  `json:"costMicroPerSecond"`
	PriceVersion        string `json:"priceVersion"`
}

func (c BatchAudioConfig) Valid() bool {
	if _, err := uuid.Parse(c.ProviderID); err != nil {
		return false
	}
	return boundedNonempty(c.ID, 100) && !strings.HasPrefix(c.ID, "mm_") && boundedNonempty(c.Name, 100) && boundedNonempty(c.PriceVersion, 100) &&
		datedModelFamily(c.UpstreamModel, []string{"doubao-seed-audio-1-5-"}) && c.PriceMicroPerSecond > 0 && c.PriceMicroPerSecond <= maxMediaQuoteMicro/(SeedAudioMaxDurationMS/1000) && c.CostMicroPerSecond >= 0 && c.CostMicroPerSecond <= maxMediaUnitPriceMicro
}
func (c BatchAudioConfig) model() Model {
	return Model{Kind: "audio", ID: c.ID, Name: c.Name, Adapter: "ark", ProviderID: c.ProviderID, UpstreamModel: c.UpstreamModel, PriceMicro: c.PriceMicroPerSecond, CostMicro: c.CostMicroPerSecond, PriceVersion: c.PriceVersion}
}

func (s *Service) BatchAudio(ctx context.Context) (*BatchAudioConfig, error) {
	raw, err := s.Repo.Store.GetConfigValue(ctx, BatchAudioKey)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var value *BatchAudioConfig
	if err = json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	if value != nil && !value.Valid() {
		return nil, ErrInvalid
	}
	return value, nil
}

type seedAudioResult struct {
	ID      string           `json:"id"`
	Format  string           `json:"output_format"`
	Error   *json.RawMessage `json:"error"`
	Content struct {
		Audios []struct {
			URL string `json:"url"`
		} `json:"audios"`
	} `json:"content"`
	Usage struct {
		DurationMS int64 `json:"duration_ms"`
	} `json:"usage"`
}

func requireAudioReview(p *Project, index int, reason string) {
	current := &p.Shots[index]
	current.Status, current.Error = "reconciliation_required", reason
	p.Status, p.Error = current.Status, current.Error
}

// Seed Audio 是同步接口。先记录上游响应和计量，下载与结算中断只恢复原响应。
func (s *Service) submitBatchAudio(ctx context.Context, p *Project, index int, shot Shot, m Model, provider Provider) error {
	var result seedAudioResult
	diagnostic, requestErr := provider.requestDiagnostic(ctx, http.MethodPost, "/contents/generations", seedAudioBody(p, shot, m), &result)
	if requestErr != nil && (diagnostic.HTTPStatus < 200 || diagnostic.HTTPStatus >= 300) {
		return s.submissionFailure(ctx, p, index, shot, requestErr)
	}
	_, err := s.workerUpdate(ctx, p, func(v *Project) {
		current := &v.Shots[index]
		// 2xx 仍可能携带 error 或个别字段类型错误。分开保存有效证据，避免核对时误判未受理。
		if id := strings.TrimSpace(result.ID); id != "" && len(id) <= 256 {
			current.AudioRequestID = id
		}
		if ms := result.Usage.DurationMS; ms > 0 && ms <= SeedAudioMaxDurationMS {
			current.AudioDurationMS = ms
		}
		if result.Format == "wav" && len(result.Content.Audios) == 1 && ValidURL(result.Content.Audios[0].URL) {
			current.ResultURL = result.Content.Audios[0].URL
		}
		if requestErr != nil || result.Error != nil || current.AudioRequestID == "" || current.ResultURL == "" {
			requireAudioReview(v, index, "provider_audio_result_invalid")
			return
		}
		if current.AudioDurationMS == 0 {
			requireAudioReview(v, index, "provider_usage_missing")
			return
		}
		current.Status = "audio_generated"
	})
	return err
}

func (s *Service) saveBatchAudio(ctx context.Context, p *Project, index int, shot Shot) error {
	invalid := func() error {
		_, err := s.workerUpdate(ctx, p, func(v *Project) {
			v.Shots[index].ResultURL = ""
			requireAudioReview(v, index, "provider_audio_result_invalid")
		})
		return err
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("mendao:batch-audio:v1:"+p.ID)).String()
	path := s.Blobs.Path(p.TeamID, id)
	source := path
	var checksum string
	if _, err := os.Stat(path); os.IsNotExist(err) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, shot.ResultURL, nil)
		if err != nil {
			return invalid()
		}
		// 结果地址必须直出 WAV。禁止跟随跳转，同时让过期地址的 3xx 进入下面的核对流程。
		client := *s.Blobs.Client
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		response, err := client.Do(req)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		// 临时下载错误只重新读取原件，过期链接与永久错误则等管理员核实新链接。
		if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusRequestTimeout {
			return ErrInvalid
		}
		const limit = 96 << 20
		if response.StatusCode != http.StatusOK || response.ContentLength > limit {
			return invalid()
		}
		reader := bufio.NewReader(response.Body)
		head, err := reader.Peek(12)
		if err != nil && err != io.EOF {
			return err
		}
		if !isWAVHeader(head) {
			return invalid()
		}
		// 旧流程先占用了不可覆盖的交付 ID，内容损坏后即使换址也会一直读取旧文件。
		// 先验证临时文件，再原子发布。进程在发布后退出仍能复用同一个交付 ID。
		stagingID, _, stagingChecksum, err := s.Blobs.PutWithChecksum(p.TeamID, reader, limit)
		if err != nil {
			if err.Error() == "media_size_limit" {
				return invalid()
			}
			return err
		}
		source = s.Blobs.Path(p.TeamID, stagingID)
		checksum = stagingChecksum
		defer os.Remove(source)
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	probe := s.ReferenceProbe
	if probe == nil {
		probe = ProbeReferenceAudio
	}
	meta, err := probe(ctx, source)
	if err != nil || !finitePositive(meta.DurationSeconds) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := invalid(); err != nil {
			return err
		}
		// 兼容旧 worker 留下的未通过探测的文件。核对态已按租约写入，换址后允许重新保存。
		if source == path {
			return os.Remove(path)
		}
		return nil
	}
	if checksum == "" {
		checksum, err = checksumFile(source)
		if err != nil {
			return err
		}
	}
	if source != path {
		if err := os.Link(source, path); err != nil {
			if os.IsExist(err) {
				return ErrConflict
			}
			return err
		}
	}
	asset := Asset{ID: id, Name: "batch.wav", Kind: "audio", Mime: "audio/wav", Internal: true, DurationSeconds: meta.DurationSeconds, Size: info.Size(), Checksum: checksum, CreatedAt: time.Now().UTC()}
	if err = s.Repo.AddAsset(ctx, p.TeamID, asset); err != nil {
		return err
	}
	_, err = s.workerUpdate(ctx, p, func(v *Project) {
		current := &v.Shots[index]
		current.Status, current.OutputAssetID, current.ResultURL = "audio_saved", id, ""
		v.Error, current.Error = "", ""
	})
	return err
}

func batchAudioUsage(record store.UsageRecord, p *Project, shot Shot, m Model) store.UsageRecord {
	// 上游按原始时长 duration_ms 结算，成品时长、要求时长、报价均不是计费事实。
	price := (shot.AudioDurationMS*m.PriceMicro + 999) / 1000
	cost := (shot.AudioDurationMS*m.CostMicro + 999) / 1000
	record.CreditsMicro = price
	rates := mediaUnitRates(BillingUnitRequest, 1, cost)
	record.PriceSnapshot = &store.UsagePricingSnapshot{SchemaVersion: 1, CapturedAt: mediaSnapshotTime(p, record.CreatedAt), Sale: mediaUnitRates(BillingUnitRequest, 1, price), Cost: store.UsageCostSnapshot{Status: "estimated", PricingVersion: m.PriceVersion, ModelID: m.ID, Rates: &rates, EstimatedMicro: &cost}}
	return record
}
