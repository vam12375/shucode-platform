package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type BatchParameters struct {
	PortraitKey     string   `json:"portraitKey,omitempty"`
	OperationID     string   `json:"operationId"`
	Kind            string   `json:"kind"`
	ModelID         string   `json:"modelId"`
	Resolution      string   `json:"resolution"`
	AspectRatio     string   `json:"aspectRatio"`
	Duration        int      `json:"duration"`
	PromptSHA256    string   `json:"promptSha256"`
	ReferenceSHA256 []string `json:"referenceSha256"`
}
type BatchQuote struct {
	AudioConfig *SeedAudioConfig `json:",omitempty"`
	Params      BatchParameters
	ModelDigest string
	QuoteMicro  int64
}

var (
	ErrBatchModel  = errors.New("batch_model_unavailable")
	ErrBatchPrice  = errors.New("generation_quote_changed")
	ErrBatchSource = errors.New("batch_source_changed")
)

func batchDigest(b []byte) string {
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}

func (s *Service) BatchModels(ctx context.Context, team string) ([]Model, error) {
	policy, err := s.Repo.Store.GetTeamPolicy(ctx, team)
	if err != nil {
		return nil, err
	}
	models, err := s.Repo.Models(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make([]Model, 0, len(models)+1)
	// 同一渠道的多档价格共用一次可用性检查。路由池的默认渠道未启用时，不能据此隐藏可用的备用渠道。
	providers := map[string]bool{}
	ready := func(model Model) bool {
		ok, checked := providers[model.ProviderID]
		if !checked {
			_, err := s.Provider(ctx, model)
			ok = err == nil
			providers[model.ProviderID] = ok
		}
		return ok
	}
	available := func(model Model) bool {
		if len(model.Routes) == 0 {
			return ready(model)
		}
		for _, route := range model.Routes {
			model.ProviderID = route.ProviderID
			if route.Enabled && ready(model) {
				return true
			}
		}
		return false
	}
	for _, m := range models {
		// 按实际 token 计费的视频只有估算，无法对批量生产给出确定授权上限。
		// 批次只交付单份结果，无法保证按提示词动态出图的张数与费用上限。
		if !nanoBanana3(m) && !m.IsTokonHappyWan() && store.TeamModelAllowed(policy, m.ID) && m.EffectiveBillingUnit() != BillingUnitToken && (m.Kind == "image" || m.Kind == "video") && available(m) {
			allowed = append(allowed, m)
		}
	}
	audio, err := s.audioModel(ctx, policy)
	if err != nil {
		return nil, err
	}
	if audio != nil {
		allowed = append(allowed, *audio)
	}
	return allowed, nil
}

func (s *Service) QuoteBatch(ctx context.Context, team string, r BatchParameters) (BatchQuote, error) {
	q, _, err := s.quotedModel(ctx, team, r, nil)
	return q, err
}
func (s *Service) quotedModel(ctx context.Context, team string, r BatchParameters, config *SeedAudioConfig) (BatchQuote, Model, error) {
	var q BatchQuote
	id, err := uuid.Parse(r.OperationID)
	if err != nil || id == uuid.Nil || id.String() != r.OperationID || !validSourceChecksum(r.PromptSHA256) || r.ReferenceSHA256 == nil || len(r.ReferenceSHA256) > 30 {
		return q, Model{}, ErrInvalid
	}
	seen := map[string]bool{}
	for _, ref := range r.ReferenceSHA256 {
		if !validSourceChecksum(ref) || seen[ref] {
			return q, Model{}, ErrInvalid
		}
		seen[ref] = true
	}
	var m Model
	if r.Kind == "audio" {
		audio, err := s.AudioModel(ctx, team)
		if err != nil {
			return q, m, err
		}
		if audio == nil || audio.ID != r.ModelID {
			return q, m, ErrBatchModel
		}
		m = *audio
	} else {
		if config != nil {
			return q, m, ErrInvalid
		}
		models, err := s.BatchModels(ctx, team)
		if err != nil {
			return q, m, err
		}
		m, err = FindModel(models, r.ModelID, r.Kind)
		if err != nil {
			return q, m, ErrBatchModel
		}
	}
	refs := len(r.ReferenceSHA256)
	if r.PortraitKey != "" {
		if r.Kind != "video" {
			return q, m, ErrInvalid
		}
		if _, err := s.resolvePortrait(ctx, team, m, r.PortraitKey); err != nil {
			return q, m, err
		}
		refs++
	}
	price := m.PriceMicro
	if r.Kind != "audio" && !slices.Contains(ModelAspectRatios(m), r.AspectRatio) {
		return q, m, ErrInvalid
	}
	switch r.Kind {
	case "image":
		if r.Duration != 0 || !slices.Contains(ImageResolutions(m), r.Resolution) || refs > MaxReferenceImages(m) {
			return q, m, ErrInvalid
		}
		options := CanvasRequest{Kind: r.Kind, Resolution: r.Resolution, AspectRatio: r.AspectRatio, Count: 1}
		if validateSeedream55Input(m, options, refs) != nil || m.Adapter == "toapis" && validateToAPIsImageInput(m, options, refs) != nil {
			return q, m, ErrInvalid
		}
		if pricedSeedreamImage(m) {
			// 低像素档售价也可能较高，按输出档最高售价加实际需付费的参考图数封顶。
			if validateImagePricing(m) != nil {
				return q, m, ErrInvalid
			}
			pricing := m.ImagePricing
			price = 0
			for _, tier := range pricing.OutputTiers {
				price = max(price, tier.PriceMicro)
			}
			price += int64(max(0, refs-pricing.FreeInputs)) * pricing.InputPriceMicro
		}
	case "video":
		if !m.DurationSupported(r.Duration) || r.Duration <= 0 || r.Duration > 30 || !slices.Contains(m.Resolutions, r.Resolution) {
			return q, m, ErrInvalid
		}
		if refs > 0 {
			c := CanvasCapabilitiesFor(m)
			if c == nil || !slices.Contains(c.Modes, "multimodal") || refs > c.MaxImages || refs > c.MaxTotalReferences {
				return q, m, ErrInvalid
			}
		} else if m.Adapter == "toapis" && validateToAPIsInput(m, r.Resolution, r.AspectRatio, r.Duration, 0, false) != nil {
			return q, m, ErrInvalid
		}
		price = mediaVideoQuoteMicro(m, r.Resolution, r.AspectRatio, r.Duration)
		if usesVerifiedVideoOutputSeconds(m) {
			// 秒数以成片回执为准，用同一校验函数的最大合法秒数做本轮授权上限。
			for sec := int64(30); sec > 0; sec-- {
				if validVerifiedVideoOutputSeconds(m, sec) {
					price = m.PriceMicro * sec
					break
				}
			}
		}
	case "audio":
		// 批次保留目标时长，独立音频不接收目标时长。两者均按上游单轨上限授权。
		if r.Resolution != "wav" || r.AspectRatio != "" || refs != 0 ||
			config == nil && (r.Duration <= 0 || r.Duration > SeedAudioMaxDurationMS/1000) ||
			config != nil && (r.Duration != 0 || !config.valid()) {
			return q, m, ErrInvalid
		}
		price = m.PriceMicro * (SeedAudioMaxDurationMS / 1000)
	default:
		return q, m, ErrInvalid
	}
	if price <= 0 || price > maxMediaQuoteMicro {
		return q, m, ErrInvalid
	}
	// 显式启用与旧目录缺省启用语义相同，不改变此前签发的价格摘要。
	quotedModel := m
	quotedModel.Enabled = nil
	raw, err := json.Marshal(quotedModel)
	return BatchQuote{AudioConfig: config, Params: r, ModelDigest: batchDigest(raw), QuoteMicro: price}, m, err
}

func (p *Project) isQuotedGeneration() bool {
	return p.Agent != nil && (p.Agent.Entry == "batch" || p.Agent.Entry == "audio")
}

func quotedProjectID(team, user, operation, entry string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("mendao:"+entry+":v1:"+team+":"+user+":"+operation)).String()
}

func (s *Service) GetBatch(ctx context.Context, team, user, operation string) (*Project, error) {
	return s.getQuotedGeneration(ctx, team, user, operation, "batch")
}

func (s *Service) getQuotedGeneration(ctx context.Context, team, user, operation, entry string) (*Project, error) {
	id := quotedProjectID(team, user, operation, entry)
	p, err := s.Repo.Get(ctx, team, id)
	if err != nil || p == nil {
		return nil, err
	}
	if p.TeamID != team || p.UserID != user || p.ID != id || p.Agent == nil || p.Agent.Entry != entry || p.Agent.RequestID != operation {
		return nil, ErrConflict
	}
	return p, nil
}

// 复用直出项目执行器，批次有独立来源和受理命名空间，不接受画布或 Agent 接口的确认票。
func (s *Service) CreateBatch(ctx context.Context, team, user, device string, q BatchQuote, prompt string, assetIDs []string) (*Project, error) {
	if q.AudioConfig != nil {
		return nil, ErrInvalid
	}
	return s.createQuotedGeneration(ctx, team, user, device, "batch", q, prompt, assetIDs)
}

func (s *Service) createQuotedGeneration(ctx context.Context, team, user, device, entry string, q BatchQuote, prompt string, assetIDs []string) (*Project, error) {
	r := q.Params
	if strings.TrimSpace(prompt) == "" || utf8.RuneCountInString(prompt) > 10000 || batchDigest([]byte(prompt)) != r.PromptSHA256 || len(assetIDs) != len(r.ReferenceSHA256) {
		return nil, ErrInvalid
	}
	if assetIDs == nil {
		assetIDs = []string{}
	}
	request := AgentGenerationRequest{PortraitKey: r.PortraitKey, Entry: entry, AudioConfig: q.AudioConfig, RequestID: r.OperationID, Intent: "generate", Kind: r.Kind, ModelID: r.ModelID, Resolution: r.Resolution, AspectRatio: r.AspectRatio, Duration: r.Duration, Prompt: prompt, AssetIDs: assetIDs, Count: 1, ExpectedQuoteMicro: q.QuoteMicro}
	existing := func() (*Project, error) {
		p, err := s.getQuotedGeneration(ctx, team, user, r.OperationID, entry)
		if err != nil || p == nil {
			return nil, err
		}
		if !reflect.DeepEqual(p.Agent, &request) {
			return nil, ErrConflict
		}
		return p, nil
	}
	if p, err := existing(); p != nil || err != nil {
		return p, err
	}
	latest, m, err := s.quotedModel(ctx, team, r, q.AudioConfig)
	if err != nil {
		return nil, err
	}
	if q.QuoteMicro != latest.QuoteMicro || q.ModelDigest != latest.ModelDigest {
		return nil, ErrBatchPrice
	}
	if len(assetIDs) > 0 {
		assets, err := s.Repo.Assets(ctx, team)
		if err != nil {
			return nil, err
		}
		byID := map[string]Asset{}
		for _, a := range assets {
			if !a.Internal && a.Kind == "image" {
				byID[a.ID] = a
			}
		}
		for i, id := range assetIDs {
			a, ok := byID[id]
			if !ok || a.Checksum != r.ReferenceSHA256[i] {
				return nil, ErrBatchSource
			}
			if pricedSeedreamImage(m) && s.validateSeedream55Asset(ctx, a, team, false) != nil {
				return nil, ErrInvalid
			}
		}
	}
	if r.Kind == "video" {
		options, _ := directGenerationRequest(Project{Agent: &request})
		if validateCanvasOptions(m, options) != nil {
			return nil, ErrInvalid
		}
		if options.ReferenceMode == "multimodal" {
			if _, err := s.validateCanvasMultimodal(ctx, team, m, options); err != nil {
				return nil, ErrInvalid
			}
		}
	}
	now := time.Now().UTC()
	p := &Project{ID: quotedProjectID(team, user, r.OperationID, entry), TeamID: team, UserID: user, DeviceID: device, Version: 1, Status: "queued", Agent: &request, Models: []Model{m}, QuoteMicro: q.QuoteMicro, CreatedAt: now, UpdatedAt: now,
		Shots: []Shot{{Status: "pending", Attempt: 1, Plan: ShotPlan{Prompt: prompt, ImagePrompt: prompt, Duration: r.Duration}, QuoteMicro: q.QuoteMicro}}}
	if r.PortraitKey != "" {
		if err := s.Portraits.recordRole(ctx, p, m, r.PortraitKey); err != nil {
			return nil, err
		}
	}
	bindProjectIdentity(ctx, p)
	if err = s.Repo.Index(ctx, ProjectKey(team, p.ID)); err != nil {
		return nil, err
	}
	if err = s.Repo.Save(ctx, p, nil); errors.Is(err, ErrConflict) {
		if other, lookupErr := existing(); other != nil || lookupErr != nil {
			return other, lookupErr
		}
		return nil, ErrConflict
	} else if err != nil {
		return nil, err
	}
	return p, nil
}
