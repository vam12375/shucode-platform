package media

import (
	"context"
	"errors"
	"slices"
)

type CanvasTeamAssetArchive struct {
	SourceAssetID string `json:"sourceAssetId"`
	TeamAssetID   string `json:"teamAssetId,omitempty"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`
	Explicit      bool   `json:"explicit,omitempty"`
}

// CanvasArchiveInput 只传原生成者与已落盘媒体；适配器在组合层连接资产域，避免循环依赖。
type CanvasArchiveInput struct {
	TeamID, UserID, ProjectID string
	Source                    Asset
	Previous                  CanvasTeamAssetArchive
}

func generatedArchiveSources(p Project) []string {
	// 批量成片与独立音频按授权只保存媒体结果，不能触发团队资产库的自动发布。
	if p.isQuotedGeneration() {
		return nil
	}
	var sources []string
	if isDirectGeneration(p) {
		for _, shot := range p.Shots[:min(len(p.Shots), 4)] {
			if shot.Status != "succeeded" || shot.OutputAssetID == "" {
				continue
			}
			// 仅 Canvas 可明确请求尾帧；Agent 与普通制作的内部帧不归档。
			ids := []string{shot.OutputAssetID}
			for _, output := range shot.ImageOutputs {
				ids = append(ids, output.AssetID)
			}
			if p.Canvas != nil {
				ids = append(ids, shot.LastFrameAssetID)
			}
			for _, id := range ids {
				if id != "" && !slices.Contains(sources, id) {
					sources = append(sources, id)
				}
			}
		}
	} else if p.Status == "completed" && p.OutputAssetID != "" {
		// 普通视频制作的成片是唯一公开交付物，镜头输出只用于服务端合成。
		sources = append(sources, p.OutputAssetID)
	}
	return sources
}

func currentGeneratedArchives(p Project) []CanvasTeamAssetArchive {
	var out []CanvasTeamAssetArchive
	for _, source := range generatedArchiveSources(p) {
		for _, archive := range p.TeamAssetArchives {
			if archive.SourceAssetID == source {
				// 历史自动任务既不是同意发布，也不能驱动客户端轮询。
				if p.Canvas != nil && !archive.Explicit && (archive.Status == "pending" || archive.Status == "failed") {
					break
				}
				out = append(out, archive)
				break
			}
		}
	}
	return out
}

// canvasCurrentArchives 保留旧测试与兼容调用名；状态现在覆盖所有平台最终生成物。
func canvasCurrentArchives(p Project) []CanvasTeamAssetArchive { return currentGeneratedArchives(p) }

func (s *Service) saveCanvasArchive(ctx context.Context, p Project, archive CanvasTeamAssetArchive, expected *CanvasTeamAssetArchive) (Project, error) {
	for range 10 {
		current, err := s.Repo.Get(ctx, p.TeamID, p.ID)
		if err != nil {
			return p, err
		}
		if current == nil {
			return p, ErrConflict
		}
		if !slices.Contains(generatedArchiveSources(*current), archive.SourceAssetID) {
			return *current, ErrConflict
		}
		index := -1
		for i, old := range current.TeamAssetArchives {
			if old.SourceAssetID == archive.SourceAssetID {
				// 并发worker的旧IO结果不能覆盖后来确认的归档事实；deleted不可逆。
				if old == archive || old.Status == "deleted" || expected == nil || old != *expected {
					return *current, nil
				}
				index = i
				break
			}
		}
		if index < 0 && expected != nil {
			return *current, ErrConflict
		}
		next, err := s.Mutate(ctx, current.TeamID, current.ID, current.Version, func(v *Project) error {
			if index < 0 {
				v.TeamAssetArchives = append(v.TeamAssetArchives, archive)
			} else {
				v.TeamAssetArchives[index] = archive
			}
			return nil
		})
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return *current, err
		}
		return *next, nil
	}
	return p, ErrConflict
}

// PublishCanvasOutput 只写入指定成功来源的授权。重复确认不重排已提交的请求，失败则需重新确认。
func (s *Service) PublishCanvasOutput(ctx context.Context, team, user, id, source string) (*Project, error) {
	p, err := s.Repo.Get(ctx, team, id)
	if err != nil {
		return nil, err
	}
	if p == nil || p.ID != id || p.TeamID != team || p.Canvas == nil || p.Agent != nil {
		return nil, ErrAssetNotFound
	}
	if user == "" || p.UserID != user {
		return nil, ErrAssetForbidden
	}
	if !slices.Contains(generatedArchiveSources(*p), source) {
		return nil, ErrAssetNotFound
	}
	var expected *CanvasTeamAssetArchive
	for _, previous := range p.TeamAssetArchives {
		if previous.SourceAssetID != source {
			continue
		}
		if previous.Status == "saved" || previous.Status == "deleted" || (previous.Explicit && previous.Status == "pending") {
			return p, nil
		}
		expected = &previous
		break
	}
	next, err := s.saveCanvasArchive(ctx, *p, CanvasTeamAssetArchive{SourceAssetID: source, Status: "pending", Explicit: true}, expected)
	if err != nil {
		return nil, err
	}
	return &next, nil
}

// 旧版会把所有成功输出视作待上传。画布只有显式 pending 可复制；saved 只核验墓碑，绝不补建。
func (s *Service) canvasPublishQueue(ctx context.Context, p Project) (Project, []string) {
	var pending []string
	for _, receipt := range currentGeneratedArchives(p) {
		switch receipt.Status {
		case "pending":
			if receipt.Explicit {
				pending = append(pending, receipt.SourceAssetID)
			}
		case "saved":
			deleted, err := s.Repo.Store.IsTeamAssetDeleted(ctx, p.TeamID, receipt.TeamAssetID)
			if err == nil && deleted {
				next := receipt
				next.Status = "deleted"
				next.Error = ""
				if stored, err := s.saveCanvasArchive(ctx, p, next, &receipt); err == nil {
					p = stored
				}
			}
		}
	}
	return p, pending
}

func (s *Service) reconcileCanvasArchives(ctx context.Context, p Project) Project {
	var queue []string
	if p.Canvas != nil {
		if len(p.TeamAssetArchives) == 0 {
			return p
		}
		p, queue = s.canvasPublishQueue(ctx, p)
	} else {
		queue = generatedArchiveSources(p)
	}
	if s.ArchiveCanvasOutput == nil || len(queue) == 0 {
		return p
	}
	// 非画布生成按原策略收录；画布不能用投影视图覆盖旧授权或删除记录。
	if current := currentGeneratedArchives(p); p.Canvas == nil && !slices.Equal(current, p.TeamAssetArchives) {
		next, err := s.Mutate(ctx, p.TeamID, p.ID, p.Version, func(v *Project) error {
			v.TeamAssetArchives = current
			return nil
		})
		if err != nil {
			return p
		}
		p = *next
	}
	assets, err := s.Repo.AssetsForPlayback(ctx, p.TeamID)
	if err != nil {
		return p
	}
	sources := map[string]Asset{}
	for _, asset := range assets {
		sources[asset.ID] = asset
	}
	for _, sourceID := range queue {
		if ctx.Err() != nil {
			break
		}
		archive := CanvasTeamAssetArchive{SourceAssetID: sourceID, Status: "pending"}
		found := false
		for _, previous := range p.TeamAssetArchives {
			if previous.SourceAssetID == sourceID {
				archive, found = previous, true
				break
			}
		}
		if archive.Status == "deleted" || (p.Canvas != nil && (!archive.Explicit || archive.Status != "pending")) {
			continue
		}
		if !found {
			p, err = s.saveCanvasArchive(ctx, p, archive, nil)
			if err != nil {
				continue
			}
			for _, stored := range p.TeamAssetArchives {
				if stored.SourceAssetID == archive.SourceAssetID {
					archive = stored
					break
				}
			}
			if archive.Status == "deleted" {
				continue
			}
		}
		result := CanvasTeamAssetArchive{SourceAssetID: sourceID, Status: "failed", Error: "canvas_archive_retrying"}
		if source, ok := sources[sourceID]; ok {
			result = s.ArchiveCanvasOutput(ctx, CanvasArchiveInput{TeamID: p.TeamID, UserID: p.UserID, ProjectID: p.ID, Source: source, Previous: archive})
		}
		result.Explicit = archive.Explicit
		if result != archive {
			if next, err := s.saveCanvasArchive(ctx, p, result, &archive); err == nil {
				p = next
			}
		}
	}
	return p
}
