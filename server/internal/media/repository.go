package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

var ErrConflict = errors.New("media_version_conflict")
var ErrInvalid = errors.New("media_invalid_input")
var errModelNotConfigured = errors.New("model_not_configured")
var ErrCanvasToolPolicyDenied = errors.New("canvas_tool_policy_denied")
var ErrCanvasMediaQuoteLimit = errors.New("canvas_media_quote_exceeds_limit")

type Repository struct{ Store store.PlatformStore }

func ProjectKey(team, id string) string { return "media:project:" + team + ":" + id }
func assetKey(team string) string       { return "media:assets:" + team }
func (r Repository) Models(ctx context.Context) ([]Model, error) {
	models, _, err := r.ModelCatalog(ctx)
	if err != nil {
		return nil, err
	}
	// 控制台可先保存 Tokon 模型；专用渠道启用并填好密钥后，目录与任务准入才会提供相应型号。
	available := models[:0]
	tokonProviders := map[string]*store.UpstreamProviderRecord{}
	for _, model := range models {
		if !model.IsEnabled() {
			continue
		}
		upstreamModel := strings.TrimSpace(model.UpstreamModel)
		if model.IsTokonSeedance25Flash() || model.TokonSeedream || TokonSeedreamGroup(upstreamModel) != "" || model.IsTokonHappyWan() || isTokonHappyWanUpstream(upstreamModel) {
			provider, checked := tokonProviders[model.ProviderID]
			if !checked {
				provider, err = r.Store.GetUpstreamProvider(ctx, model.ProviderID)
				if err != nil {
					return nil, err
				}
				tokonProviders[model.ProviderID] = provider
			}
			if model.IsTokonSeedance25Flash() && !TokonSeedance25FlashProviderAvailable(provider) ||
				!TokonSeedreamProviderAvailable(model, provider) || !TokonHappyWanProviderAvailable(model, provider) {
				continue
			}
		}
		available = append(available, model)
	}
	return available, nil
}

// ModelCatalog 从同一次读取派生控制台展示内容与 CAS 基线，避免显示值和版本属于两次不同的写入。
func (r Repository) ModelCatalog(ctx context.Context) ([]Model, []byte, error) {
	raw, err := r.Store.GetConfigValue(ctx, ConfigKey)
	if err != nil {
		return nil, nil, err
	}
	models := []Model{}
	if len(raw) > 0 {
		err = json.Unmarshal(raw, &models)
	}
	for index := range models {
		models[index] = normalizeTokonHappyWanModel(NormalizeSeedanceDuration(models[index]))
	}
	return models, raw, err
}

// 制作单冻结了模型参数和价格，新生成动作只复验当前目录中的显式停用状态。
func (r Repository) checkModelEnabled(ctx context.Context, modelIDs ...string) error {
	models, _, err := r.ModelCatalog(ctx)
	if err != nil {
		return err
	}
	for _, model := range models {
		if !model.IsEnabled() && slices.Contains(modelIDs, model.ID) {
			return errModelNotConfigured
		}
	}
	return nil
}
func (r Repository) Get(ctx context.Context, team, id string) (*Project, error) {
	p, _, err := r.readProject(ctx, team, id)
	return p, err
}

func (r Repository) readProject(ctx context.Context, team, id string) (*Project, []byte, error) {
	raw, err := r.Store.GetMediaProject(ctx, team, id)
	if err != nil || len(raw) == 0 {
		return nil, nil, err
	}
	var p Project
	err = json.Unmarshal(raw, &p)
	return &p, raw, err
}

func (r Repository) Save(ctx context.Context, p *Project, expected []byte) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if expected != nil {
		raw, err = preserveProjectSnapshotFields(expected, raw)
		if err != nil {
			return err
		}
	}
	// 旧项目缺少后来新增的零值字段，按现版结构重编码会产生假冲突。比较本次读到的快照。
	ok, err := r.Store.CompareAndSwapMediaProject(ctx, p.TeamID, p.ID, expected, raw)
	if err != nil {
		return err
	}
	if !ok {
		return ErrConflict
	}
	return nil
}
func updateJSON[T any](ctx context.Context, s store.PlatformStore, key string, empty T, mutate func(*T) error) error {
	for range 20 {
		raw, err := s.GetConfigValue(ctx, key)
		if err != nil {
			return err
		}
		value := empty
		if len(raw) > 0 {
			if err = json.Unmarshal(raw, &value); err != nil {
				return err
			}
		}
		if err = mutate(&value); err != nil {
			return err
		}
		out, err := json.Marshal(value)
		if err != nil {
			return err
		}
		ok, err := s.CompareAndSwapConfigValue(ctx, key, raw, out)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrConflict
}

// Index 已由规范化关系表 media_projects(team_id, project_id, seq) 取代全平台单一 JSON 索引行，
// 保留无副作用方法以维持调用方与测试契约兼容。
func (r Repository) Index(_ context.Context, _ string) error {
	return nil
}
func (r Repository) All(ctx context.Context) ([]Project, error) {
	return r.Projects(ctx, "")
}

// Projects 直接查询规范化表 media_projects（按 seq 保持历史顺序），
// 消除全平台单一 IndexKey 热点与 N 批次 config 读取。
func (r Repository) Projects(ctx context.Context, teamID string) ([]Project, error) {
	rows, err := r.Store.ListMediaProjects(ctx, teamID)
	if err != nil {
		return nil, err
	}
	out := make([]Project, 0, len(rows))
	for _, data := range rows {
		if len(data) == 0 {
			continue
		}
		var p Project
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, err
		}
		if teamID == "" || p.TeamID == teamID {
			out = append(out, p)
		}
	}
	return out, nil
}
func (r Repository) AssetByID(ctx context.Context, team, id string, includeDeleted bool) (*Asset, error) {
	raw, err := r.Store.GetMediaAsset(ctx, team, id)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var rec assetRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if !includeDeleted && rec.DeletedAt != "" {
		return nil, nil
	}
	return &rec.Asset, nil
}
func (r Repository) Assets(ctx context.Context, team string) ([]Asset, error) {
	rows, err := r.Store.ListMediaAssets(ctx, team, false)
	if err != nil {
		return nil, err
	}
	out := make([]Asset, 0, len(rows))
	for _, raw := range rows {
		var record assetRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return nil, err
		}
		if record.DeletedAt == "" {
			out = append(out, record.Asset)
		}
	}
	return out, nil
}
func (r Repository) AddAsset(ctx context.Context, team string, a Asset) error {
	return r.addOwnedAsset(ctx, team, a, AssetActor{})
}
func (r Repository) addOwnedAsset(ctx context.Context, team string, a Asset, actor AssetActor) error {
	raw, err := json.Marshal(assetRecord{Asset: a, UploaderID: actor.UserID, UploaderName: actor.Name})
	if err != nil {
		return err
	}
	_, _, err = r.Store.InsertMediaAssetIfAbsent(ctx, team, a.ID, raw, 10000)
	if errors.Is(err, store.ErrMediaAssetLimit) {
		return fmt.Errorf("asset_limit")
	}
	return err
}

func (r Repository) RemoveAsset(ctx context.Context, team, id string) error {
	return r.Store.DeleteActiveMediaAsset(ctx, team, id)
}

func (r Repository) UpsertInternalAsset(ctx context.Context, team string, asset Asset) error {
	if !asset.Internal || asset.ID == "" || asset.Kind != "video" {
		return ErrInvalid
	}
	for range 20 {
		raw, err := r.Store.GetMediaAsset(ctx, team, asset.ID)
		if err != nil {
			return err
		}
		var rec assetRecord
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &rec); err != nil {
				return err
			}
			if !rec.Internal {
				return ErrConflict
			}
			rec.Asset = asset
		} else {
			rec = assetRecord{Asset: asset}
		}
		out, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		ok, err := r.Store.CompareAndSwapMediaAsset(ctx, team, asset.ID, raw, out, 10000)
		if errors.Is(err, store.ErrMediaAssetLimit) {
			return fmt.Errorf("asset_limit")
		}
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrConflict
}
