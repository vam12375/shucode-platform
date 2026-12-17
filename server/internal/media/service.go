package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/credits"
	"github.com/vam12375/shucode-platform/server/internal/routepool"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"hash/crc32"
	"log/slog"
	"reflect"
	"strconv"
	"sync"
	"time"
)

type Service struct {
	Repo                Repository
	Blobs               Blobs
	Provider            func(context.Context, Model) (Provider, error)
	WorkerID            string
	SourceParser        *SourceParser
	ReferenceProbe      func(context.Context, string) (ReferenceMetadata, error)
	ArchiveCanvasOutput func(context.Context, CanvasArchiveInput) CanvasTeamAssetArchive
	RouteScheduler      *routepool.Scheduler
}

func (s *Service) Create(ctx context.Context, team, user, device, id string, b Brief) (*Project, error) {
	if err := validateAdaptiveBrief(b); err != nil {
		return nil, err
	}
	if err := validateStoryBrief(b); err != nil {
		return nil, err
	}
	if err := validateFinishingOptions(b); err != nil {
		return nil, err
	}
	if b.SourceOnly {
		return s.CreateReferenceAnalysis(ctx, team, user, device, id, b.ReferenceAssetID)
	}
	if _, e := uuid.Parse(id); e != nil {
		return nil, ErrInvalid
	}
	if existing, e := s.Repo.Get(ctx, team, id); e != nil {
		return nil, e
	} else if existing != nil {
		if b.ReferenceAssetID != "" && b.ReferenceAssetID == existing.Brief.ReferenceAssetID {
			b.ReferenceDurationSeconds = existing.Brief.ReferenceDurationSeconds
			b.ReviewPlan = true
		}
		// 自动检索请求重放复用首次绑定，避免新上传素材改变同 requestId 的制作内容。
		if len(b.AssetIDs) == 0 {
			b.AssetIDs = existing.Brief.AssetIDs
		}
		// 直出批次的空 Brief 可能与普通项目的空请求相等，跨入口不能据此认定重放。
		if existing.Agent != nil || existing.UserID != user || !reflect.DeepEqual(existing.Brief, b) {
			return nil, ErrConflict
		}
		return existing, nil
	}
	if e := s.validateFinishing(ctx, b); e != nil {
		return nil, e
	}
	models, e := s.Repo.Models(ctx)
	if e != nil {
		return nil, e
	}
	policy, e := s.Repo.Store.GetTeamPolicy(ctx, team)
	if e != nil {
		return nil, e
	}
	if !store.TeamModelAllowed(policy, b.VideoModel) || (b.ImageModel != "" && !store.TeamModelAllowed(policy, b.ImageModel)) {
		return nil, fmt.Errorf("model_not_allowed")
	}
	assets, e := s.Repo.Assets(ctx, team)
	if e != nil {
		return nil, e
	}
	if b.ReferenceAssetID != "" {
		found := false
		for _, asset := range assets {
			if asset.ID == b.ReferenceAssetID && asset.Kind == "video" && asset.DurationSeconds > 0 && asset.DurationSeconds <= MaxReferenceSeconds {
				b.ReferenceDurationSeconds = asset.DurationSeconds
				b.ReviewPlan = true
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("reference_asset_not_found")
		}
	} else if len(b.AssetIDs) == 0 {
		b.AssetIDs = matchProductAssets(b.Product, assets)
		if len(b.AssetIDs) == 0 {
			return nil, fmt.Errorf("product_assets_not_found")
		}
	}
	if e = ValidateBrief(b, models, assets); e != nil {
		return nil, e
	}
	if b.Finishing != nil {
		if e = s.validateBrandAsset(ctx, &Project{TeamID: team, Brief: b}, b.Finishing.Brand); e != nil {
			return nil, e
		}
	}
	snapshot, e := s.freezeTemplate(ctx, b, models)
	if e != nil {
		return nil, e
	}
	now := time.Now().UTC()
	p := &Project{TemplateSnapshot: snapshot, ID: id, TeamID: team, UserID: user, DeviceID: device, Version: 1, Status: "draft", Brief: b, Shots: []Shot{}, Models: models, CreatedAt: now, UpdatedAt: now}
	bindProjectIdentity(ctx, p)
	if e = s.Repo.Index(ctx, ProjectKey(team, id)); e != nil {
		return nil, e
	}
	if e = s.Repo.Save(ctx, p, nil); e != nil {
		return nil, e
	}
	return p, nil
}
func (s *Service) Mutate(ctx context.Context, team, id string, version int64, fn func(*Project) error) (*Project, error) {
	p, expected, e := s.Repo.readProject(ctx, team, id)
	if e != nil {
		return nil, e
	}
	if p == nil {
		return nil, fmt.Errorf("project_not_found")
	}
	if version != 0 && version != p.Version {
		return nil, ErrConflict
	}
	if e = fn(p); e != nil {
		return nil, e
	}
	p.Version++
	p.UpdatedAt = time.Now().UTC()
	if e = s.Repo.Save(ctx, p, expected); e != nil {
		return nil, e
	}
	return p, nil
}
func (s *Service) Bind(ctx context.Context, team, id string, version int64, a Analysis, selections ...*TemplateSelection) (*Project, error) {
	if len(selections) > 1 {
		return nil, ErrInvalid
	}
	var selection *TemplateSelection
	if len(selections) == 1 {
		selection = selections[0]
	}
	return s.bindAnalysis(ctx, team, id, version, a, selection, nil)
}

// BindWithDirection 将分析后的用户方向和模板选择作为同一 planning 版本受理。
func (s *Service) BindWithDirection(ctx context.Context, team, id string, version int64, a Analysis, selection *TemplateSelection, direction *string) (*Project, error) {
	return s.bindAnalysis(ctx, team, id, version, a, selection, direction)
}
func (s *Service) SetPlan(ctx context.Context, team, id string, version int64, input string, plan Plan) (*Project, error) {
	p, err := s.Repo.Get(ctx, team, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("project_not_found")
	}
	if err = s.validateFinishing(ctx, p.Brief); err != nil {
		return nil, err
	}
	return s.acceptAnalysisPlan(ctx, team, id, version, input, plan)
}

func (s *Service) Revise(ctx context.Context, team, id string, version int64, plan Plan) (*Project, error) {
	return s.Mutate(ctx, team, id, version, func(p *Project) error {
		if p.Status != "review" {
			return ErrConflict
		}
		normalized, err := s.normalizeNewPlan(ctx, p, plan)
		if err != nil {
			return err
		}
		plan = normalized
		if err := validateReplicaReadinessRevision(p, plan); err != nil {
			return err
		}
		if p.RetryContext != nil {
			// 换模型后旧成功镜头可能超过新模型时长；按重规划上下文校验，保留成功段准入例外。
			if _, _, err := s.buildRetryPlan(ctx, p, plan); err != nil {
				return err
			}
		} else if err := s.validateAdaptivePlan(ctx, p.Brief, plan, p.Models, p.TemplateSnapshot); err != nil {
			return err
		}
		if err := validateSourceBoundaries(p, plan); err != nil {
			return err
		}
		plan, err = referenceReviewPlan(p, plan)
		if err != nil {
			return err
		}
		var shots []Shot
		var total int64
		if p.RetryContext != nil {
			shots, total, err = s.buildRetryPlan(ctx, p, plan)
		} else {
			shots, total, err = buildShotsWithReferenceScript(p.Brief, plan, p.Models, revisionReferenceScriptVersion(p, plan))
		}
		if err != nil {
			return err
		}
		if p.Brief.GenerationMode == "video_reference" {
			model, findErr := FindModel(p.Models, p.Brief.VideoModel, "video")
			if findErr != nil || model.VideoReference == nil {
				return fmt.Errorf("video_reference_unsupported")
			}
			for i := range shots {
				if shots[i].Plan.ReferenceVideoAssetID == "" {
					// 保存审阅脚本只重新派生执行与报价；真实完整片段由显式生成动作准备。
					continue
				}
				start, end := shots[i].Plan.SourceStart, shots[i].Plan.SourceEnd
				source, resolveErr := s.resolveVideoReference(ctx, team, p.Brief.ReferenceAssetID, &start, &end, model.VideoReference.MaxDurationSeconds)
				if resolveErr != nil {
					return resolveErr
				}
				if source.Checksum != p.SourceChecksum {
					return fmt.Errorf("video_source_changed")
				}
				if _, resolveErr = s.validateUploadedReferenceClip(ctx, team, source, shots[i].Plan.ReferenceVideoAssetID); resolveErr != nil {
					return resolveErr
				}
				shots[i].ReferenceVideoAssetID = shots[i].Plan.ReferenceVideoAssetID
				// 音频绑定是可选降级项：未传时不校验，传了就必须通过同源与字节校验。
				if shots[i].Plan.ReferenceAudioAssetID != "" {
					if model.VideoReference.MaxAudioSeconds <= 0 {
						return fmt.Errorf("video_reference_audio_unsupported")
					}
					if _, resolveErr = s.validateUploadedReferenceAudio(ctx, team, source, shots[i].Plan.ReferenceAudioAssetID); resolveErr != nil {
						return resolveErr
					}
					shots[i].ReferenceAudioAssetID = shots[i].Plan.ReferenceAudioAssetID
				}
			}
			if err = preserveReferencePreparationState(p, plan, shots, total); err != nil {
				return err
			}
		} else {
			for _, shot := range shots {
				if shot.Plan.ReferenceVideoAssetID != "" {
					return ErrInvalid
				}
			}
		}
		p.Plan, p.Shots, p.QuoteMicro = &plan, shots, total
		return nil
	})
}
func (s *Service) Action(ctx context.Context, team, id string, version int64, action string) (*Project, error) {
	return s.action(ctx, team, id, version, action, "", "analysis_failed")
}

// FailAnalysis 只保存有限业务码；原始模型异常可能含请求内容，不能成为制作单错误。
func (s *Service) FailAnalysis(ctx context.Context, team, id string, version int64, input, code string) (*Project, error) {
	if input == "" {
		return nil, ErrInvalid
	}
	switch code {
	case "video_replica_reference_mapping_invalid":
	case "video_replica_purpose_invalid", "video_replica_adaptation_required", "video_replica_adaptation_invalid", "video_replica_adaptation_conflict", "video_replica_adaptation_blocked", "video_replica_adaptation_revision_required", "video_replica_adaptation_unavailable", "video_replica_target_description_required":
	case "analysis_failed", "video_analysis_scope_invalid", "video_analysis_scope_budget_exhausted", "video_analysis_scope_unavailable", "source_timeline_invalid", "source_url_mismatch", "source_report_invalid", "video_reference_duration_unsupported", "model_not_configured", "duration_or_budget_exceeded", "video_reference_plan_invalid", "video_reference_prompt_limit", "video_reference_unsupported", "video_reference_image_limit", "first_frame_required", "reference_images_required", "video_source_changed", "video_plan_copy_invalid", "video_research_invalid", "video_story_invalid", "video_story_review_required", "video_story_review_conflict", "narration_empty", "narration_too_long", "narration_script_mismatch":
	default:
		return nil, ErrInvalid
	}
	return s.action(ctx, team, id, version, "analysis-failed", input, code)
}

func (s *Service) action(ctx context.Context, team, id string, version int64, action, input, failureCode string) (*Project, error) {
	discardedComposition := ""
	var discardedCompositionState *Project
	p, err := s.Mutate(ctx, team, id, version, func(p *Project) error {
		switch action {
		case "generate":
			if p.Status != "review" {
				return ErrConflict
			}
			if p.Plan == nil {
				return ErrInvalid
			}
			normalized := p.normalizeAcceptedPlan(*p.Plan)
			var normalizeErr error
			normalized, normalizeErr = normalizeReplicaAdaptationPlan(p.Brief, normalized)
			if normalizeErr != nil {
				return normalizeErr
			}
			// 准入在项目 CAS 内再次检查，不能用 UI 绕过或把“暂不执行”占位计划排入付费队列。
			if err := validateReplicaGenerationReady(p.Brief, normalized); err != nil {
				return err
			}
			p.Plan = &normalized
			if p.RetryContext != nil {
				if _, _, err := s.buildRetryPlan(ctx, p, *p.Plan); err != nil {
					return err
				}
			} else if err := s.validateAdaptivePlan(ctx, p.Brief, *p.Plan, p.Models, p.TemplateSnapshot); err != nil {
				return err
			}
			if e := s.validateFinishing(ctx, p.Brief); e != nil {
				return e
			}
			if e := validateFinishingPlan(p.Brief, narrationPlan(p)); e != nil {
				return e
			}
			p.Status = "queued"
		case "stop-template-auto":
			if !p.Brief.TemplateAutoGenerate || p.TemplateAutoStopped || p.CancelRequested || p.Analysis == nil || p.Analysis.Kind != "images" || (p.Status != "analyzing" && p.Status != "image_review") {
				return ErrConflict
			}
			p.TemplateAutoStopped = true
		case "cancel":
			if p.Status == "completed" || p.Status == "cancelled" {
				return ErrConflict
			}
			p.CancelRequested = true
			if p.Status == "draft" || p.Status == "analyzing" || p.Status == "analysis_ready" || p.Status == "source_ready" || p.Status == "image_review" || p.Status == "review" || p.Status == "analysis_failed" {
				p.Status = "cancelled"
			}
		case "analysis-failed":
			// 版本与输入在同一 CAS 路径检查，旧会话终态不能结束后来绑定的新输入。
			sameFailedAdaptation := p.Status == "analysis_failed" && input != "" && p.Analysis != nil && p.Analysis.Kind == "adaptation" && p.Analysis.InputID == input && p.SourceAnalysis != nil && p.Plan == nil && len(p.Shots) == 0 && !p.CancelRequested
			if (p.Status != "analyzing" && !sameFailedAdaptation) || (input != "" && (p.Analysis == nil || p.Analysis.InputID != input)) {
				return ErrConflict
			}
			p.Status = "analysis_failed"
			p.Error = failureCode
		case "retry":
			if p.Status != "failed" {
				return ErrConflict
			}
			if p.CancelRequested {
				return ErrConflict
			}
			if p.Composition != nil {
				if p.LeaseOwner != "" && p.LeaseUntil.After(time.Now()) {
					return ErrConflict
				}
				// 已接受后期重试只读原片和缓存音轨；不能回到视频/TTS供应商准入。
				if err := s.validateCompositionMedia(ctx, p, p.Composition.Edit); err != nil {
					return err
				}
				discardedComposition = p.CompositionAssetID
				previous := *p
				discardedCompositionState = &previous
				p.CompositionAssetID = ""
				p.Status = "composing"
				p.Error = ""
				return nil
			}
			if e := s.validateFinishing(ctx, p.Brief); e != nil {
				return e
			}
			if e := validateFinishingPlan(p.Brief, narrationPlan(p)); e != nil {
				return e
			}
			if p.Narration != nil && (p.Narration.Status == "submitting" || p.Narration.Status == "unknown") {
				return fmt.Errorf("narration_submission_unknown")
			}
			if referencePreparationFailure(p.Error) {
				return s.retryReferencePreparation(ctx, p)
			}
			var remaining int64
			if p.CompositionAssetID != "" && p.CompositionAssetID != p.OutputAssetID {
				// 初次成片QA失败也要退休损坏稳定身份，否则显式重试会永远恢复同一坏文件。
				discardedComposition = p.CompositionAssetID
				previous := *p
				discardedCompositionState = &previous
				p.CompositionAssetID = ""
			}
			for i := range p.Shots {
				shot := &p.Shots[i]
				if shot.Status == "failed" {
					if shot.ReservationID != "" {
						return ErrConflict
					}
					shot.Status = "pending"
					shot.Error = ""
					shot.ProviderError = nil
					shot.Attempt++
					shot.ReservationID = ""
					shot.VideoTaskID = ""
					shot.ImageTaskID = ""
					shot.ImageNextQueryAt = time.Time{}
					shot.PendingChargeMicro = 0
					shot.ReservedMicro = 0
					shot.Stage = ""
					shot.ResultURL = ""
				}
				if shot.Status != "succeeded" {
					remaining += shot.QuoteMicro - shot.ChargedMicro
				}
			}
			// 普通视频制作不再按旧预算拦截；媒体工具仍绑定用户确认的报价。
			if isDirectGeneration(*p) && remaining+p.ChargedMicro > p.QuoteMicro {
				return fmt.Errorf("budget_exceeded")
			}
			p.Status = "queued"
			p.Error = ""
		default:
			return ErrInvalid
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if discardedComposition != "" && discardedComposition != p.OutputAssetID {
		_ = s.cleanupRetiredComposition(ctx, discardedCompositionState, discardedComposition)
	}
	if (action == "cancel" || action == "analysis-failed") && p.AnalysisFee != nil && p.AnalysisChargedMicro == 0 && (p.Status == "cancelled" || p.Status == "analysis_failed") {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.releaseFixedFee(cleanup, p.TeamID, p.UserID, *p.AnalysisFee); err != nil && !errors.Is(err, ErrConflict) {
			return nil, err
		}
	}
	return p, nil
}

const (
	mediaIOWorkerConcurrency      = 12
	mediaComposeWorkerConcurrency = 2
)

type mediaWorkerPools struct {
	io       *audioWorkers
	compose  *audioWorkers
	audio    *audioWorkers
	mu       sync.Mutex
	inflight map[string]struct{}
}

func newMediaWorkerPools() *mediaWorkerPools {
	return &mediaWorkerPools{
		io:       &audioWorkers{slots: make(chan struct{}, mediaIOWorkerConcurrency)},
		compose:  &audioWorkers{slots: make(chan struct{}, mediaComposeWorkerConcurrency)},
		audio:    newAudioWorkers(),
		inflight: map[string]struct{}{},
	}
}

func (p *mediaWorkerPools) Wait() {
	p.io.Wait()
	p.compose.Wait()
	p.audio.Wait()
}

func (p *mediaWorkerPools) dispatch(pool *audioWorkers, key string, fn func()) bool {
	p.mu.Lock()
	if _, busy := p.inflight[key]; busy {
		p.mu.Unlock()
		return true
	}
	p.inflight[key] = struct{}{}
	p.mu.Unlock()

	started := pool.tryStart(func() {
		defer func() {
			p.mu.Lock()
			delete(p.inflight, key)
			p.mu.Unlock()
		}()
		fn()
	})
	if !started {
		p.mu.Lock()
		delete(p.inflight, key)
		p.mu.Unlock()
		return false
	}
	return true
}

func (p Project) needsCompose(now time.Time) bool {
	if (p.Status != "running" && p.Status != "composing") || p.CancelRequested {
		return false
	}
	if p.LeaseOwner != "" && p.LeaseUntil.After(now) {
		return false
	}
	if _, isDirect := directGenerationRequest(p); isDirect {
		return false
	}
	return p.workerShotIndex() < 0
}

func (p Project) isActiveMediaStatus() bool {
	switch p.Status {
	case "queued", "running", "composing", "cancelling", "analysis_settling":
		return true
	default:
		return false
	}
}

func (s *Service) Run(ctx context.Context) {
	pools := newMediaWorkerPools()
	defer pools.Wait()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tickPools(ctx, pools)
		}
	}
}

// Tick 同步推进单轮任务；长期运行的 Run 拆分 IO 池、独立 FFmpeg 合成池与音频池并发执行，消除队头阻塞。
func (s *Service) Tick(ctx context.Context) {
	s.tick(ctx, nil)
}

func (s *Service) tick(ctx context.Context, audio *audioWorkers) {
	checks, err := s.Repo.Store.ListDueMediaProjectChecks(ctx, time.Now(), 32)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("读取到期媒体项目失败", "error", err)
		}
		return
	}
	dispatched := 0
	for _, check := range checks {
		if ctx.Err() != nil {
			return
		}
		var p Project
		now := time.Now()
		if err := json.Unmarshal(check.Value, &p); err != nil {
			slog.Warn("媒体项目快照解析失败", "key", check.Key)
			s.scheduleCheck(ctx, check, now.Add(time.Minute))
			continue
		}
		if audio != nil && p.needsAudioIO(now) {
			checkCopy := check
			projectCopy := p
			if dispatched < cap(audio.slots) && audio.tryStart(func() {
				next, wroteVersion := s.tickProjectTracked(ctx, projectCopy, now)
				s.scheduleCheckTracked(ctx, checkCopy, wroteVersion, next, now)
			}) {
				dispatched++
			} else {
				s.scheduleCheck(ctx, checkCopy, now)
			}
			continue
		}
		next, wroteVersion := s.tickProjectTracked(ctx, p, now)
		s.scheduleCheckTracked(ctx, check, wroteVersion, next, now)
	}
}

func (s *Service) tickPools(ctx context.Context, pools *mediaWorkerPools) {
	checks, err := s.Repo.Store.ListDueMediaProjectChecks(ctx, time.Now(), 32)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("读取到期媒体项目失败", "error", err)
		}
		return
	}
	for _, check := range checks {
		if ctx.Err() != nil {
			return
		}
		var p Project
		now := time.Now()
		if err := json.Unmarshal(check.Value, &p); err != nil {
			// 单条损坏快照不能阻塞本批其余任务；保留调度记录供修复后恢复。
			slog.Warn("媒体项目快照解析失败", "key", check.Key)
			s.scheduleCheck(ctx, check, now.Add(time.Minute))
			continue
		}
		// 按负载类型路由至隔离池：FFmpeg 合成进独立 2 槽合成池，长耗时同步音频进音频池，其余轮询/提交/下载进 IO 池。
		targetPool := pools.io
		switch {
		case p.needsAudioIO(now):
			targetPool = pools.audio
		case p.needsCompose(now):
			targetPool = pools.compose
		}
		checkCopy := check
		projectCopy := p
		if !pools.dispatch(targetPool, checkCopy.Key, func() {
			next, wroteVersion := s.tickProjectTracked(ctx, projectCopy, now)
			s.scheduleCheckTracked(ctx, checkCopy, wroteVersion, next, now)
		}) {
			// 目标池已满，重排至当前时刻队尾，避免阻塞其他可立即执行的池。
			s.scheduleCheck(ctx, checkCopy, now)
		}
	}
}

func (s *Service) scheduleCheck(ctx context.Context, check store.MediaProjectCheck, next time.Time) {
	if err := s.Repo.Store.ScheduleMediaProjectCheck(ctx, check.Key, check.Generation, next); err != nil && ctx.Err() == nil {
		slog.Warn("保存媒体项目检查时间失败", "key", check.Key, "error", err)
	}
}

// scheduleCheckTracked 修复 worker 自身写入推进 generation 后旧 check.Generation 导致退避/移出队列静默失效的问题。
func (s *Service) scheduleCheckTracked(ctx context.Context, check store.MediaProjectCheck, wroteVersion int64, next, now time.Time) {
	if wroteVersion > 0 && (next.IsZero() || next.After(now)) {
		if err := s.Repo.Store.ScheduleMediaProjectCheckForVersion(ctx, check.Key, wroteVersion, next); err != nil && ctx.Err() == nil {
			slog.Warn("按项目版本保存媒体项目检查时间失败", "key", check.Key, "version", wroteVersion, "error", err)
		}
		return
	}
	s.scheduleCheck(ctx, check, next)
}

// 历史终态且所有归档均已 saved/deleted 的项目由数据库 media_archive_deletion 触发器精确唤醒，
// 不再每 10~20 分钟重入实时 NOT backfill 队列挤占活跃任务窗口。
func nextArchiveCheck(p Project, now time.Time) time.Time {
	var delay time.Duration
	archives := currentGeneratedArchives(p)
	// 只有非画布项目才需要为缺失回执的来源排队。
	if p.Canvas == nil && len(archives) != len(generatedArchiveSources(p)) {
		return now
	}
	active := p.isActiveMediaStatus()
	for _, archive := range archives {
		switch archive.Status {
		case "deleted":
		case "saved":
			// 活跃运行中的长退避项目仍保留归档复核间隔；历史终态项目移出队列，由批准删除触发器即时唤醒。
			if active && delay == 0 {
				offset := time.Duration(crc32.ChecksumIEEE([]byte(p.ID))%600) * time.Second
				delay = 10*time.Minute + offset
			}
		case "failed":
			if p.Canvas != nil {
				continue
			}
			// 回执从 pending 首次写为 failed 会主动唤醒；持续失败时等待容量或权限恢复。
			delay = time.Minute
		default:
			return now
		}
	}
	if delay > 0 {
		return now.Add(delay)
	}
	return time.Time{}
}

func (s *Service) tickProject(ctx context.Context, p Project, now time.Time) time.Time {
	next, _ := s.tickProjectTracked(ctx, p, now)
	return next
}

func (s *Service) tickProjectTracked(ctx context.Context, p Project, now time.Time) (time.Time, int64) {
	initialVersion := p.Version
	wroteVersionOf := func(cur Project) int64 {
		if cur.Version != initialVersion {
			return cur.Version
		}
		return 0
	}
	// 归档独立于生成终态；画布只处理显式请求与已保存副本的删除。
	p = s.reconcileCanvasArchives(ctx, p)
	if p.Status == "cancelled" && p.CompositionAssetID != "" {
		// 合成落盘与取消可并发；稳定身份让取消后的恢复轮次能幂等删除最终媒体，避免团队资产留下孤儿。
		if p.LeaseOwner != "" && p.LeaseUntil.After(now) {
			return p.LeaseUntil, wroteVersionOf(p)
		}
		claimed, claimErr := s.Mutate(ctx, p.TeamID, p.ID, p.Version, func(v *Project) error {
			v.LeaseOwner = s.WorkerID
			v.LeaseUntil = time.Now().Add(workerLeaseDuration(v.Brief.Resolution))
			return nil
		})
		if claimErr != nil {
			return now, wroteVersionOf(p)
		}
		_ = s.cleanupCancelledComposition(ctx, claimed)
		released, _ := s.workerUpdate(ctx, claimed, func(v *Project) { v.LeaseOwner = ""; v.LeaseUntil = time.Time{} })
		if released != nil {
			return nextArchiveCheck(*released, time.Now()), released.Version
		}
		return now, 0
	}
	if p.Status == "analysis_settling" {
		_, _ = s.finishAnalysisFee(ctx, &p)
		return now, wroteVersionOf(p)
	}
	if (p.Status == "analysis_failed" || p.Status == "cancelled") && p.AnalysisFee != nil && p.AnalysisChargedMicro == 0 {
		// 状态落盘与关闭收费身份之间可能退出；轮询恢复关闭，取消/失败仍为零扣。
		if err := s.releaseFixedFee(ctx, p.TeamID, p.UserID, *p.AnalysisFee); err != nil {
			return now.Add(time.Minute), wroteVersionOf(p)
		}
		return nextArchiveCheck(p, now), wroteVersionOf(p)
	}
	legacy := p.legacyCanvasUsageShot()
	tokonFlash, tokonModel := p.pendingTokonFlashUsage()
	settlement := p.confirmedCanvasUsageShot()
	recovering := legacy >= 0 || tokonFlash >= 0 || settlement >= 0
	if !recovering && p.Status != "queued" && p.Status != "running" && p.Status != "composing" && p.Status != "cancelling" {
		return nextArchiveCheck(p, now), wroteVersionOf(p)
	}
	if p.LeaseOwner != "" && p.LeaseUntil.After(now) {
		return p.LeaseUntil, wroteVersionOf(p)
	}
	if !recovering {
		// 领租和释放都会写快照并再次唤醒。用本批快照直接回执限频时间，取消已受理任务也要等到期再查询。
		// 项目写入会推进调度代次，旧回执不会盖掉并发唤醒。长退避期间仍按需提前复核归档。
		if due := p.workerQueryAt(); due.After(now) {
			if archive := nextArchiveCheck(p, now); !archive.IsZero() && archive.Before(due) {
				return archive, wroteVersionOf(p)
			}
			return due, wroteVersionOf(p)
		}
	}
	var verifiedSeconds int64
	if tokonFlash >= 0 && p.Shots[tokonFlash].OutputAssetID != "" {
		// 先核验归档原件，再用当前版本竞争租约。证据不足时不写回项目，避免反复唤醒核对任务。
		seconds, err := s.archivedTokonSeconds(ctx, p.TeamID, p.Shots[tokonFlash], tokonModel)
		if err != nil {
			return now.Add(time.Minute), wroteVersionOf(p)
		}
		if seconds == 0 {
			return nextArchiveCheck(p, now), wroteVersionOf(p)
		}
		verifiedSeconds = seconds
	}
	claimed, e := s.Mutate(ctx, p.TeamID, p.ID, p.Version, func(v *Project) error {
		if legacy >= 0 {
			v.resumeLegacyCanvasVideo(legacy)
		} else if tokonFlash >= 0 {
			v.Shots[tokonFlash].ProviderOutputSeconds = verifiedSeconds
			v.Shots[tokonFlash].Status, v.Shots[tokonFlash].Error = "video_ready", ""
			v.Status, v.Error = "running", ""
		}
		v.LeaseOwner = s.WorkerID
		v.LeaseUntil = time.Now().Add(workerLeaseDuration(v.Brief.Resolution))
		return nil
	})
	if e != nil {
		return now, wroteVersionOf(p)
	}
	if settlement >= 0 {
		// 管理员证据已在 CAS 中固化。账本与项目写入之间退出时沿用原身份结算。
		_, _ = s.settleCanvasVideoUsage(ctx, claimed, settlement)
		return now, 0
	}
	// 所有付费请求前先持久化 submitting；崩溃后只查询已知任务，不盲目重发。
	e = s.step(ctx, claimed)
	if e != nil && !errors.Is(e, ErrConflict) {
		_, _ = s.workerUpdate(ctx, claimed, func(v *Project) { recordWorkerFailure(v, e) })
	}
	released, _ := s.workerUpdate(ctx, claimed, func(v *Project) { v.LeaseOwner = ""; v.LeaseUntil = time.Time{} })
	if released == nil {
		return now, 0
	}
	afterNow := time.Now()
	// 按放租后的权威快照直接计算下一次唤醒时刻（含限频退避与终态退队），消除一次白跑的立即重唤醒。
	if !released.isActiveMediaStatus() &&
		released.legacyCanvasUsageShot() < 0 &&
		func() bool { idx, _ := released.pendingTokonFlashUsage(); return idx < 0 }() &&
		released.confirmedCanvasUsageShot() < 0 {
		return nextArchiveCheck(*released, afterNow), released.Version
	}
	if due := released.workerQueryAt(); due.After(afterNow) {
		if archive := nextArchiveCheck(*released, afterNow); !archive.IsZero() && archive.Before(due) {
			return archive, released.Version
		}
		return due, released.Version
	}
	return afterNow, released.Version
}

func recordWorkerFailure(v *Project, cause error) {
	index := v.workerShotIndex()
	recordProviderDiagnostic(v, index, "worker", providerDiagnosticFrom(cause))
	v.Error = "media_worker_retrying"
	allDone := index < 0
	// 供应商片段已全部完成后只剩合成；取消优先保留稳定产物 ID，供下一次 lease 清理未交付媒体。
	if allDone && v.CancelRequested {
		v.Status = "cancelled"
		return
	}
	// 基础设施错误保留阶段、身份与锁定售价；只有已完成付费阶段的合成失败可安全显式重试。
	if allDone {
		v.Status = "failed"
		v.Error = "composition_failed"
	}
	// 新后期的配置/配音错误已确定，不能留在 running 无限重试或丢失未知受理事实。
	if v.Brief.Finishing != nil {
		if code := finishingFailureCode(cause); code != "" {
			v.Status, v.Error = "failed", code
		}
		if v.CancelRequested {
			v.Status = "cancelled"
		}
	}
}

func (s *Service) workerUpdate(ctx context.Context, p *Project, fn func(*Project)) (*Project, error) {
	for range 10 {
		current, e := s.Repo.Get(ctx, p.TeamID, p.ID)
		if e != nil || current == nil {
			return nil, e
		}
		if current.LeaseOwner != s.WorkerID || !current.LeaseUntil.After(time.Now()) {
			return nil, ErrConflict
		}
		next, e := s.Mutate(ctx, p.TeamID, p.ID, current.Version, func(v *Project) error { fn(v); return nil })
		if errors.Is(e, ErrConflict) {
			continue
		}
		return next, e
	}
	return nil, ErrConflict
}
func (s *Service) storeImageOutput(ctx context.Context, team, rawURL string) (Asset, error) {
	a, e := s.Blobs.Download(ctx, team, rawURL, "image")
	if e != nil {
		return a, e
	}
	e = s.Repo.AddAsset(ctx, team, a)
	return a, e
}
func tokenRateString(microPerMillion int64) string {
	return strconv.FormatFloat(float64(microPerMillion)/credits.MicroCreditsPerCredit, 'f', 6, 64)
}

func (s *Service) usage(p *Project, shot Shot, m Model) store.UsageRecord {
	deviceID := p.DeviceID
	if p.BillingDeviceID != "" {
		deviceID = p.BillingDeviceID
	}
	record := store.UsageRecord{ID: shot.ReservationID, RequestID: "media:" + shot.ReservationID, UserID: p.UserID, TeamID: p.TeamID, BillingBindingID: p.BillingBindingID, DeviceTokenID: deviceID, Model: "media:" + m.ID, UpstreamModel: m.UpstreamModel, ProviderID: m.ProviderID, CreditsMicro: shot.pendingCharge(), Status: store.UsageStatusOk, CreatedAt: time.Now().UTC()}
	if pricedSeedreamImage(m) {
		record.CreditsMicro = shot.ImageChargeMicro
		cost := mediaUnitRates(BillingUnitRequest, 1, shot.ImageCostMicro)
		record.PriceSnapshot = &store.UsagePricingSnapshot{SchemaVersion: 1, CapturedAt: mediaSnapshotTime(p, record.CreatedAt), Sale: mediaUnitRates(BillingUnitRequest, 1, shot.ImageChargeMicro), Cost: store.UsageCostSnapshot{Status: "estimated", PricingVersion: m.PriceVersion, ModelID: m.ID, Rates: &cost, EstimatedMicro: &shot.ImageCostMicro}}
		return record
	}
	priceRate, costRate, tokenBilling := mediaVideoTokenRates(p, m)
	if m.Kind != "video" || !tokenBilling || shot.ProviderUsageTokens <= 0 {
		return mediaUnitUsage(record, p, shot, m)
	}
	rate := shot.TokenRateMicroPerMillion
	if rate <= 0 {
		rate = priceRate
	}
	if shot.TokenCostMicroPerMillion > 0 {
		costRate = shot.TokenCostMicroPerMillion
	}
	record.OutputTokens = shot.ProviderUsageTokens
	record.CreditsMicro = shot.TokenChargeMicro
	if record.CreditsMicro <= 0 {
		record.CreditsMicro = videoTokenChargeMicro(shot.ProviderUsageTokens, rate)
	}
	sale := store.UsagePriceSnapshot{
		Unit:              "token",
		Quantity:          shot.ProviderUsageTokens,
		InputPerMtok:      "0.000000",
		OutputPerMtok:     tokenRateString(rate),
		CacheReadPerMtok:  "0.000000",
		CacheWritePerMtok: "0.000000",
		Multiplier:        "1.000000",
		Currency:          "CNY",
	}
	costStatus := "estimated"
	if costRate <= 0 {
		costStatus = "unknown"
	}
	cost := sale
	cost.OutputPerMtok = tokenRateString(costRate)
	var estimatedMicro *int64
	if costRate > 0 {
		value := videoTokenChargeMicro(shot.ProviderUsageTokens, costRate)
		estimatedMicro = &value
	}
	record.PriceSnapshot = &store.UsagePricingSnapshot{
		SchemaVersion: 1,
		CapturedAt:    mediaSnapshotTime(p, record.CreatedAt),
		Sale:          sale,
		Cost: store.UsageCostSnapshot{
			Status:         costStatus,
			PricingVersion: m.PriceVersion,
			ModelID:        m.ID,
			Rates:          &cost,
			EstimatedMicro: estimatedMicro,
		},
	}
	return record
}
