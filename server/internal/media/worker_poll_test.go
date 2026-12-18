package media

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

// 只统计调度批查之后的单项读取和快照 CAS，调度表本身的回执不算项目写入。
type workerPollStore struct {
	store.PlatformStore
	projectKey, assetsKey            string
	reads, writes, assets, providers int
}

func countWorkerPoll(f *fixture, p *Project) *workerPollStore {
	db := &workerPollStore{PlatformStore: f.s.Repo.Store, projectKey: ProjectKey(p.TeamID, p.ID), assetsKey: assetKey(p.TeamID)}
	f.s.Repo.Store = db
	provider := f.s.Provider
	f.s.Provider = func(ctx context.Context, m Model) (Provider, error) {
		db.providers++
		return provider(ctx, m)
	}
	return db
}

func (db *workerPollStore) GetMediaProject(ctx context.Context, teamID, projectID string) ([]byte, error) {
	if ProjectKey(teamID, projectID) == db.projectKey {
		db.reads++
	}
	return db.PlatformStore.GetMediaProject(ctx, teamID, projectID)
}

func (db *workerPollStore) CompareAndSwapMediaProject(ctx context.Context, teamID, projectID string, old, value []byte) (bool, error) {
	if ProjectKey(teamID, projectID) == db.projectKey {
		db.writes++
	}
	return db.PlatformStore.CompareAndSwapMediaProject(ctx, teamID, projectID, old, value)
}

func (db *workerPollStore) ListMediaAssets(ctx context.Context, teamID string, includeDeleted bool) ([][]byte, error) {
	if assetKey(teamID) == db.assetsKey {
		db.assets++
	}
	return db.PlatformStore.ListMediaAssets(ctx, teamID, includeDeleted)
}

func (db *workerPollStore) GetConfigValue(ctx context.Context, key string) ([]byte, error) {
	switch key {
	case db.projectKey:
		db.reads++
	case db.assetsKey:
		db.assets++
	}
	return db.PlatformStore.GetConfigValue(ctx, key)
}

func (db *workerPollStore) CompareAndSwapConfigValue(ctx context.Context, key string, old, value []byte) (bool, error) {
	if key == db.projectKey {
		db.writes++
	}
	return db.PlatformStore.CompareAndSwapConfigValue(ctx, key, old, value)
}

func (db *workerPollStore) checkSleeping(t *testing.T, due time.Time) store.MediaProjectCheck {
	t.Helper()
	if db.reads != 0 || db.writes != 0 || db.providers != 0 || db.assets != 0 {
		t.Fatalf("轮询等待期产生额外工作：项目单读 %d，写入 %d，供应商解析 %d，素材读取 %d", db.reads, db.writes, db.providers, db.assets)
	}
	before, err := db.ListDueMediaProjectChecks(t.Context(), due.Add(-time.Nanosecond), 32)
	if err != nil || len(before) != 0 {
		t.Fatalf("提前唤醒：%d %v", len(before), err)
	}
	at, err := db.ListDueMediaProjectChecks(t.Context(), due, 32)
	if err != nil || len(at) != 1 || at[0].Key != db.projectKey {
		t.Fatalf("未按约定时间唤醒：%d %v", len(at), err)
	}
	return at[0]
}

func TestWorkerPollImageBackoffAndCancellation(t *testing.T) {
	ctx := t.Context()
	f, p := newToAPIsImageFixture(t, 0)
	f.s.Tick(ctx)
	f.queryCode.Store(429)
	forceImageQueryDue(t, f, p)
	f.s.Tick(ctx)
	p = current(t, f.fixture, p)
	due := p.Shots[0].ImageNextQueryAt
	if time.Until(due) < 25*time.Second || f.queries.Load() != 1 {
		t.Fatal("未记录模拟上游的 Retry-After")
	}
	db := countWorkerPoll(f.fixture, p)
	f.s.WorkerID = uuid.NewString()
	f.s.Tick(ctx)
	f.s.Tick(ctx)
	stale := db.checkSleeping(t, due)
	// 取消产生新代次。并发 worker 迟到的休眠回执不能覆盖这次唤醒。
	p, err := f.s.Action(ctx, f.team, p.ID, p.Version, "cancel")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ScheduleMediaProjectCheck(ctx, stale.Key, stale.Generation, due.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	checks, err := db.ListDueMediaProjectChecks(ctx, time.Now(), 32)
	if err != nil || len(checks) != 1 || checks[0].Generation == stale.Generation {
		t.Fatal("旧回执覆盖取消唤醒", err)
	}
	db.reads, db.writes = 0, 0
	f.s.Tick(ctx)
	db.checkSleeping(t, due)
	if f.queries.Load() != 1 || !p.CancelRequested {
		t.Fatal("已受理任务取消后仍须遵守限频")
	}
	f.queryCode.Store(0)
	forceImageQueryDue(t, f, p)
	for range 6 {
		f.s.Tick(ctx)
	}
	p = current(t, f.fixture, p)
	if p.Status != "cancelled" || p.ChargedMicro != 10_000_000 || p.Shots[1].Status != "pending" || f.posts.Load() != 1 || f.queries.Load() != 2 {
		t.Fatalf("取消应只结算已受理镜头：状态 %s，实扣 %d，提交 %d，查询 %d", p.Status, p.ChargedMicro, f.posts.Load(), f.queries.Load())
	}
}

func TestWorkerPollMagiPrioritizesPublicationAndReadyDownload(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	video, err := os.ReadFile("testdata/blue.mp4")
	if err != nil {
		t.Fatal(err)
	}
	f.video = video
	m := toapisMagiFixtureModel()
	due := time.Now().UTC().Add(time.Minute)
	p := &Project{ID: uuid.NewString(), TeamID: f.team, UserID: f.user, Status: "running", Version: 1,
		Canvas: &CanvasRequest{Kind: "video", ModelID: m.ID}, Models: []Model{m},
		Shots: []Shot{{Status: "succeeded", OutputAssetID: "a"}, {Status: "video_running", VideoTaskID: "task", VideoNextQueryAt: due}, {Status: "pending"}},
	}
	if err := f.s.Repo.Save(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	db := countWorkerPoll(f, p)
	f.s.Tick(ctx)
	db.checkSleeping(t, due)
	if _, err = f.s.PublishCanvasOutput(ctx, f.team, f.user, p.ID, "a"); err != nil {
		t.Fatal(err)
	}
	published := 0
	f.s.ArchiveCanvasOutput = func(_ context.Context, in CanvasArchiveInput) CanvasTeamAssetArchive {
		published++
		if !in.Previous.Explicit || in.Source.ID != "a" {
			t.Fatal("未获授权的归档")
		}
		return CanvasTeamAssetArchive{SourceAssetID: in.Source.ID, TeamAssetID: uuid.NewString(), Status: "saved"}
	}
	db.reads, db.writes = 0, 0
	f.s.Tick(ctx)
	if published != 1 || db.writes != 1 || db.providers != 0 {
		t.Fatalf("应仅写发布回执：发布 %d，写入 %d，供应商解析 %d", published, db.writes, db.providers)
	}
	p = current(t, f, p)
	db.reads, db.writes, db.assets = 0, 0, 0
	// 同一份已发布快照，长退避先复核归档，短退避先查原任务。
	now := due.Add(-time.Hour)
	if next := f.s.tickProject(ctx, *p, now); !next.Equal(nextArchiveCheck(*p, now)) || !next.After(now) || !next.Before(due) {
		t.Fatalf("长退避错过已发布副本的复核时间，实际调度至 %v", next)
	}
	f.s.Tick(ctx)
	db.checkSleeping(t, due)
	_, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Shots[1].Status = "video_ready"
		v.Shots[1].ResultURL = f.server.URL + "/result.mp4"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.s.Tick(ctx)
	p = current(t, f, p)
	if p.Shots[1].Status != "video_saved" || p.Shots[2].Status != "pending" || f.videoDownloads.Load() != 1 || db.providers != 0 || published != 1 {
		t.Fatalf("结果链接不应等待下次轮询：%s", p.Shots[1].Status)
	}
}

func TestWorkerPollRespectsLiveLeaseAndRecoversExpiredLease(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	m := toapisMagiFixtureModel()
	due := time.Now().UTC().Add(time.Minute)
	p := &Project{
		ID: uuid.NewString(), TeamID: f.team, UserID: f.user, Version: 1, Status: "queued",
		Agent: &AgentGenerationRequest{Kind: "video", ModelID: m.ID}, Models: []Model{m},
		LeaseOwner: uuid.NewString(), LeaseUntil: due.Add(time.Minute),
		Shots: []Shot{{Status: "video_ready", VideoTaskID: "task", VideoNextQueryAt: due}},
	}
	if err := f.s.Repo.Save(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/videos/generations/task" {
			t.Errorf("预期查询原任务，实际 %s %s", r.Method, r.URL.Path)
		}
		f.queries.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer upstream.Close()
	f.s.Provider = func(context.Context, Model) (Provider, error) {
		return Provider{Adapter: "toapis", BaseURL: upstream.URL, Client: upstream.Client()}, nil
	}
	db := countWorkerPoll(f, p)
	f.s.Tick(ctx)
	db.checkSleeping(t, p.LeaseUntil)
	// 模拟旧 worker 退出。没有结果链接的历史 video_ready 仍要等原查询到期。
	p, err := f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.LeaseUntil = time.Now().Add(-time.Minute)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	db.reads, db.writes = 0, 0
	f.s.Tick(ctx)
	db.checkSleeping(t, due)
	if _, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Shots[0].VideoNextQueryAt = time.Now().Add(-time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.s.Tick(ctx)
	p = current(t, f, p)
	shot := p.Shots[0]
	if shot.Error != "provider_query_retrying" || time.Until(shot.VideoNextQueryAt) < 55*time.Second || p.LeaseOwner != "" || f.queries.Load() != 1 {
		t.Fatalf("到期后应查询原任务并保存限频时间，实际 %s，查询 %d 次", shot.Error, f.queries.Load())
	}
	db.reads, db.writes, db.providers = 0, 0, 0
	f.s.Tick(ctx)
	db.checkSleeping(t, shot.VideoNextQueryAt)
}

func TestWorkerPollOnlyCurrentShotControlsWait(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	p := f.project(t)
	_, err := f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Shots[1].Status = "image_running"
		v.Shots[1].ImageNextQueryAt = time.Now().Add(time.Hour)
		v.Shots[0].VideoNextQueryAt = time.Now().Add(time.Hour)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.s.Tick(ctx)
	f.failQueries.Store(true)
	f.s.Tick(ctx)
	f.s.Tick(ctx)
	p = current(t, f, p)
	if p.Status != "failed" || f.submits.Load() != 1 || f.queries.Load() != 1 {
		t.Fatalf("后续镜头或普通视频残留时间阻塞当前镜头：%s", p.Status)
	}
}

func TestWorkerAcceptedReferenceDoesNotRecheckInputs(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	p, clip := wholeReferenceWorkerProject(t, f)
	video, err := os.ReadFile("testdata/blue.mp4")
	if err != nil {
		t.Fatal(err)
	}
	f.video, f.failFirstVideoDownload = video, true
	sourcePath := f.s.Blobs.Path(f.team, p.Brief.ReferenceAssetID)
	probes, outputProbes := 0, 0
	var outputPath string
	probe := f.s.ReferenceProbe
	f.s.ReferenceProbe = func(ctx context.Context, path string) (ReferenceMetadata, error) {
		if path == sourcePath {
			probes++
		} else {
			outputProbes++
			outputPath = path
		}
		return probe(ctx, path)
	}
	f.s.Tick(ctx)
	p = current(t, f, p)
	id := p.Shots[0].ReservationID
	if probes != 1 || id == "" || p.Shots[0].Status != "video_running" {
		t.Fatal("提交前应复验原片并持久化任务")
	}
	if err := os.Remove(f.s.Blobs.Path(f.team, clip)); err != nil {
		t.Fatal(err)
	}
	db := countWorkerPoll(f, p)
	f.s.Tick(ctx)
	p = current(t, f, p)
	if p.Shots[0].Status != "video_ready" || p.Shots[0].ReservationID != id || db.assets != 0 || probes != 1 {
		t.Fatalf("查询阶段复验了输入：状态 %s，目录读取 %d，原片探测 %d", p.Shots[0].Status, db.assets, probes)
	}
	if err := os.Remove(sourcePath); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Action(ctx, f.team, p.ID, p.Version, "cancel"); err != nil {
		t.Fatal(err)
	}
	f.s.WorkerID = uuid.NewString()
	for _, want := range []string{"video_saved", "succeeded"} {
		f.s.Tick(ctx)
		p = current(t, f, p)
		if p.Shots[0].Status != want {
			t.Fatalf("恢复状态 %s，预期 %s", p.Shots[0].Status, want)
		}
	}
	f.s.Tick(ctx)
	p = current(t, f, p)
	usage, err := db.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
	if err != nil || len(usage) != 1 || usage[0].ID != id || usage[0].CreditsMicro != 50_000_000 || p.ChargedMicro != usage[0].CreditsMicro || p.Status != "cancelled" {
		t.Fatalf("受理后应按原身份结算一次：%s %d %v", p.Status, p.ChargedMicro, err)
	}
	if outputProbes != 1 || outputPath != f.s.Blobs.Path(f.team, p.Shots[0].OutputAssetID) {
		t.Fatalf("成片落盘后应探测一次，实际 %d 次", outputProbes)
	}
	// 迁移至规范化表 media_assets 后，AddAsset 直接单行插入，查询和落盘全程不再拉取全团队素材列表。
	if probes != 1 || db.assets != 0 || f.queries.Load() != 1 || f.videoDownloads.Load() != 2 || f.submits.Load() != 1 {
		t.Fatalf("原片探测 %d，素材读取 %d，查询 %d，下载 %d，提交 %d", probes, db.assets, f.queries.Load(), f.videoDownloads.Load(), f.submits.Load())
	}
}

func TestWorkerAcceptedReferenceImageSettlesBeforeRecheckingAudio(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	p, _ := wholeReferenceWorkerProject(t, f)
	audio, err := f.s.UploadReferenceAudio(ctx, f.team, p.Brief.ReferenceAssetID, p.SourceChecksum, 0, 5, bytes.NewReader(narrationFixtureWAV(5)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Models[0].VideoReference.MaxAudioSeconds = 5
		v.Shots[0].ReferenceAudioAssetID = audio.ID
		v.Brief.ImageModel = "i"
		v.Models = append(v.Models, toapisImageModel("gpt-image-2", "2K"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			f.submits.Add(1)
			fmt.Fprint(w, `{"id":"image-task","status":"pending"}`)
			return
		}
		f.queries.Add(1)
		fmt.Fprintf(w, `{"id":"image-task","status":"completed","result":{"type":"image","data":[{"url":%q}]}}`, f.server.URL+"/result.png")
	}))
	defer upstream.Close()
	f.s.Provider = func(context.Context, Model) (Provider, error) {
		return Provider{Adapter: "toapis", BaseURL: upstream.URL, Client: upstream.Client()}, nil
	}
	f.s.Tick(ctx)
	p = current(t, f, p)
	id := p.Shots[0].ReservationID
	if id == "" || p.Shots[0].Status != "image_running" {
		t.Fatal("异步首帧未受理")
	}
	if err = os.Remove(f.s.Blobs.Path(f.team, audio.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Shots[0].ImageNextQueryAt = time.Time{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	db := countWorkerPoll(f, p)
	for range 4 { // 原任务查询、下载失败、重试落盘、结算。
		f.s.Tick(ctx)
	}
	p = current(t, f, p)
	// 迁移至规范化表 media_assets 后，首帧落盘通过单行插入登记资产，不再全量读取素材目录。
	if p.Shots[0].Status != "image_ready" || db.assets != 0 || f.imageDownloads.Load() != 2 || f.queries.Load() != 1 {
		t.Fatalf("首帧应独立完成，状态 %s，素材读取 %d 次", p.Shots[0].Status, db.assets)
	}
	f.s.Tick(ctx)
	p = current(t, f, p)
	usage, err := db.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
	if err != nil || len(usage) != 1 || usage[0].ID != id || p.ChargedMicro != 10_000_000 || p.Error != "video_reference_audio_invalid" || f.submits.Load() != 1 {
		t.Fatalf("新视频提交前需复验音频并保留首帧账单，状态 %s，错误 %s，实扣 %d，查询账单 %v", p.Status, p.Error, p.ChargedMicro, err)
	}
}

func TestWorkerReferenceRetryRechecksChangedSource(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	p, _ := wholeReferenceWorkerProject(t, f)
	f.s.Tick(ctx)
	f.failQueries.Store(true)
	f.s.Tick(ctx)
	f.s.Tick(ctx)
	p = current(t, f, p)
	if p.Status != "failed" || p.Error != "provider_failed" || f.submits.Load() != 1 {
		t.Fatal("模拟上游未明确拒绝原任务")
	}
	if _, err := f.s.Action(ctx, f.team, p.ID, p.Version, "retry"); err != nil {
		t.Fatal(err)
	}
	corruptReferenceFile(t, f.s.Blobs.Path(f.team, p.Brief.ReferenceAssetID))
	f.s.Tick(ctx)
	p = current(t, f, p)
	if p.Status != "failed" || p.Error != "video_source_changed" || p.Shots[0].ReservationID != "" || f.submits.Load() != 1 {
		t.Fatalf("重试未复验原片，状态 %s，错误 %s，提交 %d 次", p.Status, p.Error, f.submits.Load())
	}
}

// 保持文件大小不变，只有实际校验字节摘要才能拒绝。
func corruptReferenceFile(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerReferenceChecksBeforeBothSubmissions(t *testing.T) {
	for _, stage := range []string{"pending", "image_ready"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			f := setup(t)
			p, clip := wholeReferenceWorkerProject(t, f)
			_, err := f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
				v.Brief.ImageModel = "i"
				v.Models = append(v.Models, Model{ID: "i", Kind: "image", ProviderID: "fixture", Adapter: "ark", PriceMicro: 20_000_000})
				v.Shots[0].Status = stage
				if stage == "image_ready" {
					v.Shots[0].ImageAssetID = "a"
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			corruptReferenceFile(t, f.s.Blobs.Path(f.team, clip))
			f.s.Tick(ctx)
			p = current(t, f, p)
			if p.Status != "failed" || p.Error != "video_reference_clip_invalid" || p.Shots[0].ReservationID != "" || f.submits.Load() != 0 {
				t.Fatalf("未在提交前拒绝损坏片段：%s %s", p.Status, p.Error)
			}
		})
	}
}
