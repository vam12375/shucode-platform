package apiapp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type overviewReadCounter struct {
	store.PlatformStore
	lists, lookups atomic.Int64
}

func (r *overviewReadCounter) ListMediaAssets(ctx context.Context, team string, deleted bool) ([][]byte, error) {
	r.lists.Add(1)
	return r.PlatformStore.ListMediaAssets(ctx, team, deleted)
}
func (r *overviewReadCounter) GetMediaAsset(ctx context.Context, team, id string) ([]byte, error) {
	r.lookups.Add(1)
	return r.PlatformStore.GetMediaAsset(ctx, team, id)
}

func TestMediaOverviewNarrationUsesOneAssetQuery(t *testing.T) {
	f, token, team := newUserConfigPolicyFixture(t)
	s := f.deps.Media
	s.Blobs.Root = t.TempDir()
	ctx := t.Context()
	reads := &overviewReadCounter{PlatformStore: s.Repo.Store}
	s.Repo.Store = reads
	expected := make(map[string]bool)
	for i := range 52 {
		id, size, err := s.Blobs.Put(team, bytes.NewBufferString("audio"), 16)
		if err != nil {
			t.Fatal(err)
		}
		a := media.Asset{ID: id, Size: size, Kind: "audio", Internal: i != 0}
		if i == 1 {
			a.Kind = "image"
		}
		if i == 2 {
			id = uuid.NewString()
		}
		if err := s.Repo.AddAsset(ctx, team, a); err != nil {
			t.Fatal(err)
		}
		p := &media.Project{ID: uuid.NewString(), TeamID: team, Status: "completed", Version: 1, Narration: &media.NarrationState{Status: "ready", AssetID: id}}
		if i == 3 {
			p.Narration.Status = "failed"
		}
		if err := s.Repo.Save(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
		expected[p.ID] = i >= 4
	}
	response := sourceRequest(f, token, http.MethodGet, "/api/v1/media/overview", nil)
	var body struct {
		Data struct {
			Assets   []media.Asset       `json:"assets"`
			Projects []media.ProjectView `json:"projects"`
		} `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Data.Assets) != 1 || body.Data.Assets[0].Internal || len(body.Data.Projects) != len(expected) {
		t.Fatalf("overview: status %d, assets %d, projects %d", response.Code, len(body.Data.Assets), len(body.Data.Projects))
	}
	for _, v := range body.Data.Projects {
		if want, ok := expected[v.ID]; !ok || v.NarrationAvailable != want {
			t.Fatalf("project %s narration available = %v, want %v", v.ID, v.NarrationAvailable, want)
		}
	}
	t.Logf("%d projects: asset list calls=%d, point lookups=%d", len(expected), reads.lists.Load(), reads.lookups.Load())
	if reads.lists.Load() != 1 || reads.lookups.Load() != 0 {
		t.Fatal("overview repeated media asset reads")
	}
}
