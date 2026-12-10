package media

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

type countingProjectStore struct {
	store.PlatformStore
	reads int
}

func (s *countingProjectStore) GetConfigValue(ctx context.Context, key string) ([]byte, error) {
	s.reads++
	return s.PlatformStore.GetConfigValue(ctx, key)
}

// 合成一个团队的历史，包含普通终态项目与单/多输出归档；只测初始恢复完成后的空闲 Tick。
func BenchmarkMediaIdleHistory(b *testing.B) {
	ctx := context.Background()
	memory, err := store.NewMemoryStore(ctx, store.MemoryOptions{})
	if err != nil {
		b.Fatal(err)
	}
	db := &countingProjectStore{PlatformStore: memory}
	service := Service{Repo: Repository{Store: db}, WorkerID: "idle-benchmark"}
	archived := 0
	service.ArchiveCanvasOutput = func(_ context.Context, input CanvasArchiveInput) CanvasTeamAssetArchive {
		archived++
		return input.Previous
	}
	put := func(key string, value any) {
		b.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			b.Fatal(err)
		}
		if err = db.SetConfigValue(ctx, key, raw); err != nil {
			b.Fatal(err)
		}
	}
	var keys []string
	var assets []Asset
	for i := range 594 {
		p := Project{ID: fmt.Sprintf("project-%d", i), TeamID: "team", Version: 1, Status: "completed"}
		if i < 496 {
			p.Canvas = &CanvasRequest{}
			count := 1
			if i < 3 {
				count = 2
			}
			for j := range count {
				id := fmt.Sprintf("asset-%d-%d", i, j)
				assets = append(assets, Asset{ID: id, Name: id, Kind: "image"})
				p.Shots = append(p.Shots, Shot{Status: "succeeded", OutputAssetID: id})
				p.TeamAssetArchives = append(p.TeamAssetArchives, CanvasTeamAssetArchive{SourceAssetID: id, TeamAssetID: "archive-" + id, Status: "saved"})
			}
		}
		key := ProjectKey(p.TeamID, p.ID)
		keys = append(keys, key)
		put(key, p)
	}
	put(IndexKey, keys)
	put(assetKey("team"), assets)
	for range 19 {
		service.Tick(ctx)
	}
	b.ReportAllocs()
	db.reads, archived = 0, 0
	b.ResetTimer()
	for range b.N {
		service.Tick(ctx)
	}
	b.StopTimer()
	b.ReportMetric(float64(db.reads)/float64(b.N), "config-read/op")
	b.ReportMetric(float64(archived)/float64(b.N), "publisher-call/op")
}
