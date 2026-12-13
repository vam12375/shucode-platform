package media

import (
	"context"
	"encoding/json"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"slices"
	"time"
)

type LocalDelivery struct {
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	ConfirmedAt time.Time `json:"confirmedAt"`
}

func (p *Project) localDeliveryAllowed(user, device string) bool {
	return p.LocalDeliveryV1 && p.Canvas != nil && p.Agent == nil && p.Canvas.WorkspaceIdentity == "" && p.Canvas.RemoteSessionID == "" &&
		user != "" && p.UserID == user && device != "" && p.DeviceID == device && (p.Status == "completed" || p.Status == "failed" || p.Status == "cancelled")
}

func deliveryMatches(a Asset, d LocalDelivery) bool {
	return !a.Internal && a.Size > 0 && validSourceChecksum(a.Checksum) && a.Checksum == d.SHA256 && a.Size == d.Size
}

func (p *Project) PendingLocalDeliveryIDs(user, device string, assets map[string]Asset) []string {
	if !p.localDeliveryAllowed(user, device) {
		return nil
	}
	var pending []string
	for _, source := range generatedArchiveSources(*p) {
		a, ok := assets[source]
		if !ok || a.Internal || a.Size < 1 || !validSourceChecksum(a.Checksum) {
			continue
		}
		if _, confirmed := p.LocalDeliveries[source]; !confirmed {
			pending = append(pending, source)
		}
	}
	if len(pending) > 400 {
		return nil
	}
	return pending
}

func (s *Service) AcknowledgeCanvas(ctx context.Context, team, user, device, id string, acks []contracts.CanvasLocalAck) error {
	p, err := s.Repo.Get(ctx, team, id)
	if err != nil {
		return err
	}
	if p == nil || p.ID != id || p.TeamID != team || p.Canvas == nil || p.Agent != nil {
		return ErrAssetNotFound
	}
	if !p.localDeliveryAllowed(user, device) {
		return ErrAssetForbidden
	}
	items, err := s.Repo.Assets(ctx, team)
	if err != nil {
		return err
	}
	assets := make(map[string]Asset, len(items))
	for _, a := range items {
		assets[a.ID] = a
	}
	sources := generatedArchiveSources(*p)
	changes := map[string]LocalDelivery{}
	now := time.Now().UTC()
	for _, ack := range acks {
		source := ack.SourceAssetID
		a, ok := assets[source]
		if !ok || a.Internal || !slices.Contains(sources, source) {
			return ErrAssetNotFound
		}
		d := LocalDelivery{Size: ack.Size, SHA256: ack.SHA256, ConfirmedAt: now}
		if !deliveryMatches(a, d) {
			return ErrConflict
		}
		if old, ok := p.LocalDeliveries[source]; ok {
			if !deliveryMatches(a, old) {
				return ErrConflict
			}
			continue
		}
		changes[source] = d
	}
	if len(changes) == 0 {
		return nil
	}
	// 原子提交整批；并发发布或工作线程已经推进版本时，由下次 overview 重试，绝不改写首次确认时间。
	_, err = s.Mutate(ctx, team, id, p.Version, func(current *Project) error {
		if current.LocalDeliveries == nil {
			current.LocalDeliveries = map[string]LocalDelivery{}
		}
		for source, d := range changes {
			current.LocalDeliveries[source] = d
		}
		return nil
	})
	return err
}

// PreviewCanvasExpiry 只读演练，不能用作删除授权。保留期未确定，不接入自动调度。
func (s *Service) PreviewCanvasExpiry(ctx context.Context, team string, now time.Time, grace time.Duration) ([]string, error) {
	if grace <= 0 || now.IsZero() {
		return nil, ErrInvalid
	}
	projects, err := s.Repo.Projects(ctx, team)
	if err != nil {
		return nil, err
	}
	items, err := s.Repo.Assets(ctx, team)
	if err != nil {
		return nil, err
	}
	assets := make(map[string]Asset, len(items))
	for _, a := range items {
		assets[a.ID] = a
	}
	var out []string
	for _, p := range projects {
		if p.TeamID != team || !p.localDeliveryAllowed(p.UserID, p.DeviceID) {
			continue
		}
		for _, source := range generatedArchiveSources(p) {
			d, ok := p.LocalDeliveries[source]
			if !ok || d.ConfirmedAt.IsZero() || d.ConfirmedAt.Add(grace).After(now) || !deliveryMatches(assets[source], d) {
				continue
			}
			if slices.ContainsFunc(p.TeamAssetArchives, func(a CanvasTeamAssetArchive) bool {
				return a.SourceAssetID == source && (a.Status == "pending" || a.Status == "failed")
			}) {
				continue
			}
			used := false
			for _, other := range projects {
				if other.TeamID != team || other.ID == p.ID {
					continue
				}
				raw, err := json.Marshal(other)
				if err != nil {
					return nil, err
				}
				var snapshot any
				if err = json.Unmarshal(raw, &snapshot); err != nil {
					return nil, err
				}
				if referencesAsset(snapshot, "", source) {
					used = true
					break
				}
			}
			if !used {
				out = append(out, source)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
