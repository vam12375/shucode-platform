package media

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
)

var (
	ErrAssetForbidden   = errors.New("media_asset_forbidden")
	ErrAssetNotFound    = errors.New("media_asset_not_found")
	ErrAssetNameInvalid = errors.New("media_asset_name_invalid")
	ErrAssetInUse       = errors.New("media_asset_in_use")
	ErrAssetConflict    = errors.New("media_asset_conflict")
)

type AssetActor struct {
	UserID string
	Name   string
	Admin  bool
}
type assetDeletionRecord struct {
	contracts.MediaAssetDeletionRequest
	RequesterID string `json:"requesterId"`
	ReviewerID  string `json:"reviewerId,omitempty"`
}

// 管理事实与原目录共用同一个 CAS 值；公共 Asset 不暴露内部身份或墓碑。
type assetRecord struct {
	Asset
	UploaderID       string                `json:"uploaderId,omitempty"`
	UploaderName     string                `json:"uploaderName,omitempty"`
	DeletedAt        string                `json:"deletedAt,omitempty"`
	DeletionRequests []assetDeletionRecord `json:"deletionRequests,omitempty"`
}

func (a assetRecord) editable(actor AssetActor) bool {
	return !a.Internal && a.UploaderID != "" && actor.UserID != "" && (a.UploaderID == actor.UserID || actor.Admin)
}
func (a assetRecord) public(actor AssetActor) Asset {
	out := a.Asset
	management := &contracts.MediaAssetManagement{CanRename: a.editable(actor), CanRequestDeletion: a.editable(actor) && a.UploaderID == actor.UserID, UploaderName: a.UploaderName}
	for _, request := range a.DeletionRequests {
		if request.Status == "pending" {
			management.PendingDeletionID = request.ID
			management.CanRequestDeletion = false
			break
		}
	}
	out.Management = management
	return out
}
func (r Repository) assetRecords(ctx context.Context, team string) ([]assetRecord, error) {
	rows, err := r.Store.ListMediaAssets(ctx, team, true)
	if err != nil {
		return nil, err
	}
	records := make([]assetRecord, 0, len(rows))
	for _, raw := range rows {
		var rec assetRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}
func (r Repository) AssetsForPlayback(ctx context.Context, team string) ([]Asset, error) {
	records, err := r.assetRecords(ctx, team)
	if err != nil {
		return nil, err
	}
	assets := make([]Asset, 0, len(records))
	for _, a := range records {
		assets = append(assets, a.Asset)
	}
	return assets, nil
}

// OverviewAssets 在同一次目录读取中保留有效内部音频的身份。内部索引只供本团队旁白可用性判断，不能进入素材列表或响应。
type OverviewAssets struct {
	Assets   []Asset
	Library  contracts.MediaLibrary
	teamID   string
	audioIDs map[string]struct{}
}

func (r Repository) MediaLibrary(ctx context.Context, team string, actor AssetActor) ([]Asset, contracts.MediaLibrary, error) {
	overview, err := r.OverviewAssets(ctx, team, actor)
	return overview.Assets, overview.Library, err
}

func (r Repository) OverviewAssets(ctx context.Context, team string, actor AssetActor) (OverviewAssets, error) {
	records, err := r.assetRecords(ctx, team)
	overview := OverviewAssets{
		teamID:   team,
		Assets:   []Asset{},
		Library:  contracts.MediaLibrary{CanReview: actor.Admin, DeletionRequests: []contracts.MediaAssetDeletionRequest{}},
		audioIDs: make(map[string]struct{}),
	}
	if err != nil {
		return overview, err
	}
	for _, a := range records {
		if a.Internal {
			if a.Kind == "audio" && a.DeletedAt == "" {
				overview.audioIDs[a.ID] = struct{}{}
			}
			continue
		}
		if a.DeletedAt == "" {
			overview.Assets = append(overview.Assets, a.public(actor))
		}
		for _, request := range a.DeletionRequests {
			if actor.Admin || request.RequesterID == actor.UserID {
				overview.Library.DeletionRequests = append(overview.Library.DeletionRequests, request.MediaAssetDeletionRequest)
			}
		}
	}
	return overview, nil
}

func (r Repository) mutateAsset(ctx context.Context, team, id string, mutate func(*assetRecord) error) error {
	for range 20 {
		raw, err := r.Store.GetMediaAsset(ctx, team, id)
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return ErrAssetNotFound
		}
		var rec assetRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if rec.DeletedAt != "" || rec.Internal {
			return ErrAssetNotFound
		}
		if err := mutate(&rec); err != nil {
			return err
		}
		out, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		ok, err := r.Store.CompareAndSwapMediaAsset(ctx, team, id, raw, out, 0)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrAssetConflict
}
func (r Repository) RenameAsset(ctx context.Context, team, id, name string, actor AssetActor) (Asset, error) {
	name, ok := contracts.NormalizeMediaAssetName(name)
	if !ok {
		return Asset{}, ErrAssetNameInvalid
	}
	var result Asset
	err := r.mutateAsset(ctx, team, id, func(a *assetRecord) error {
		if !a.editable(actor) {
			return ErrAssetForbidden
		}
		a.Name = name
		result = a.public(actor)
		return nil
	})
	return result, err
}
func (r Repository) RequestAssetDeletion(ctx context.Context, team, id string, actor AssetActor) (contracts.MediaAssetDeletionRequest, error) {
	var result contracts.MediaAssetDeletionRequest
	err := r.mutateAsset(ctx, team, id, func(a *assetRecord) error {
		if !a.editable(actor) || a.UploaderID != actor.UserID {
			return ErrAssetForbidden
		}
		for _, request := range a.DeletionRequests {
			if request.Status == "pending" {
				result = request.MediaAssetDeletionRequest
				return nil
			}
		}
		name := strings.TrimSpace(actor.Name)
		if name == "" {
			name = "Team member"
		}
		result = contracts.MediaAssetDeletionRequest{ID: uuid.NewString(), AssetID: a.ID, AssetName: a.Name, RequesterName: name, Status: "pending", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		a.DeletionRequests = append(a.DeletionRequests, assetDeletionRecord{MediaAssetDeletionRequest: result, RequesterID: actor.UserID})
		return nil
	})
	return result, err
}
func (r Repository) ReviewAssetDeletion(ctx context.Context, team, id, decision string, actor AssetActor) (contracts.MediaAssetDeletionRequest, error) {
	var result contracts.MediaAssetDeletionRequest
	if !actor.Admin || actor.UserID == "" {
		return result, ErrAssetForbidden
	}
	status := "approved"
	if decision == "reject" {
		status = "rejected"
	} else if decision != "approve" {
		return result, ErrInvalid
	}
	for range 20 {
		assetID, raw, err := r.Store.FindMediaAssetByDeletionRequest(ctx, team, id)
		if err != nil {
			return result, err
		}
		if assetID == "" || len(raw) == 0 {
			return result, ErrAssetNotFound
		}
		var a assetRecord
		if err := json.Unmarshal(raw, &a); err != nil {
			return result, err
		}
		found := false
		for j := range a.DeletionRequests {
			request := &a.DeletionRequests[j]
			if request.ID != id {
				continue
			}
			found = true
			if request.Status != "pending" {
				if request.Status != status {
					return result, ErrAssetConflict
				}
				return request.MediaAssetDeletionRequest, nil
			}
			if status == "approved" {
				inUse, err := r.assetInUse(ctx, team, a.ID)
				if err != nil {
					return result, err
				}
				if inUse {
					return result, ErrAssetInUse
				}
			}
			request.Status = status
			request.ReviewedAt = time.Now().UTC().Format(time.RFC3339Nano)
			request.ReviewerID = actor.UserID
			if status == "approved" {
				a.DeletedAt = request.ReviewedAt
			}
			result = request.MediaAssetDeletionRequest
			break
		}
		if !found {
			return result, ErrAssetNotFound
		}
		out, err := json.Marshal(a)
		if err != nil {
			return result, err
		}
		ok, err := r.Store.CompareAndSwapMediaAsset(ctx, team, assetID, raw, out, 0)
		if err != nil {
			return result, err
		}
		if ok {
			return result, nil
		}
	}
	return result, ErrAssetConflict
}
func (r Repository) assetInUse(ctx context.Context, team, id string) (bool, error) {
	projects, err := r.Projects(ctx, team)
	if err != nil {
		return false, err
	}
	for _, p := range projects {
		if p.TeamID != team {
			continue
		}
		switch p.Status {
		case "completed", "failed", "cancelled", "deleted", "expired":
			continue
		}
		// 同时检查画布、制作单、音频、参考片和品牌 logo；新增 *AssetId 字段自动进入在用保护。
		raw, err := json.Marshal(p)
		if err != nil {
			return false, err
		}
		var value any
		if err = json.Unmarshal(raw, &value); err != nil {
			return false, err
		}
		if referencesAsset(value, "", id) {
			return true, nil
		}
	}
	return false, nil
}
func referencesAsset(value any, key, id string) bool {
	switch v := value.(type) {
	case string:
		lower := strings.ToLower(key)
		return (strings.HasSuffix(lower, "assetid") || strings.HasSuffix(lower, "assetids")) && v == id
	case []any:
		for _, item := range v {
			if referencesAsset(item, key, id) {
				return true
			}
		}
	case map[string]any:
		for child, item := range v {
			if referencesAsset(item, child, id) {
				return true
			}
		}
	}
	return false
}
