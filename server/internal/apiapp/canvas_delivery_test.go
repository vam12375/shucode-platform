package apiapp

import (
	"bytes"
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCanvasLocalDeliveryRequiresCreatorDeviceAndDurableMatchingBytes(t *testing.T) {
	f, _ := newTeamAssetTestFixture(t)
	author := newTeamAssetTestActor(t, f, "原作者")
	viewer := newTeamAssetTestActor(t, f, "同事")
	outsider := newTeamAssetTestActor(t, f, "外部")
	team := newTeamAssetTestTeam(t, f, author, viewer)
	newTeamAssetTestTeam(t, f, outsider)
	p, a, raw := seedCanvasArchiveProject(t, f, team, author)
	s := f.deps.Media
	ctx := context.Background()
	path := "/api/v1/media/generations/" + p.ID + "/ack-local"
	single := fmt.Sprintf(`{"sourceAssetId":%q,"size":%d,"sha256":%q}`, a.ID, a.Size, a.Checksum)
	post := func(actor teamAssetTestActor, items string, want int) {
		t.Helper()
		r := teamAssetTestRequest(f, actor, http.MethodPost, path, "application/json", strings.NewReader(`{"outputs":[`+items+`]}`))
		if r.Code != want || want == 200 && !strings.Contains(r.Body.String(), `"acknowledged":true`) {
			t.Fatalf("ack %d want %d: %s", r.Code, want, r.Body.String())
		}
	}
	pending := func(actor teamAssetTestActor, want bool) {
		t.Helper()
		r := teamAssetTestRequest(f, actor, http.MethodGet, "/api/v1/media/overview", "", nil)
		if r.Code != 200 || strings.Contains(r.Body.String(), `"pendingLocalDeliveryIds":["`+a.ID+`"]`) != want || strings.Contains(r.Body.String(), `"localDeliveries"`) {
			t.Fatalf("bad pending projection: %d", r.Code)
		}
	}
	mutate := func(fn func(*media.Project)) *media.Project {
		t.Helper()
		next, err := s.Mutate(ctx, team, p.ID, 0, func(p *media.Project) error { fn(p); return nil })
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	pending(author, false)
	post(author, single, 403)
	mutate(func(p *media.Project) { p.LocalDeliveryV1 = true; p.DeviceID = "different" })
	pending(author, false)
	post(author, single, 403)
	mutate(func(p *media.Project) { p.DeviceID = author.deviceID; p.Canvas.RemoteSessionID = "remote" })
	post(author, single, 403)
	before := mutate(func(p *media.Project) { p.Canvas.RemoteSessionID = "" })
	pending(author, true)
	pending(viewer, false)
	post(viewer, single, 403)
	post(outsider, single, 404)
	post(author, single+","+single, 400)
	post(author, single+","+strings.Replace(single, a.ID, uuid.NewString(), 1), 404)
	post(author, strings.Replace(single, a.Checksum, strings.Repeat("b", 64), 1), 409)
	pending(author, true)
	post(author, single, 200)
	pending(author, false)
	post(author, single, 200)
	after, err := s.Repo.Get(ctx, team, p.ID)
	if err != nil || after.Version != before.Version+1 || len(after.LocalDeliveries) != 1 || after.ChargedMicro != before.ChargedMicro || len(after.TeamAssetArchives) != 0 {
		t.Fatalf("non-idempotent %v", err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		at   time.Time
		want int
	}{{now, 0}, {now.Add(2 * time.Hour), 1}} {
		preview, err := s.PreviewCanvasExpiry(ctx, team, tc.at, time.Hour)
		if err != nil || len(preview) != tc.want {
			t.Fatalf("unexpected expiry preview %v %v", preview, err)
		}
	}
	mutate(func(p *media.Project) {
		p.TeamAssetArchives = []media.CanvasTeamAssetArchive{{SourceAssetID: a.ID, Status: "pending", Explicit: true}}
	})
	if ids, err := s.PreviewCanvasExpiry(ctx, team, now.Add(2*time.Hour), time.Hour); err != nil || len(ids) != 0 {
		t.Fatal("pending publication was not protected")
	}
	mutate(func(p *media.Project) { p.TeamAssetArchives = nil })
	other, _, _ := seedCanvasArchiveProject(t, f, team, author)
	if _, err := s.Mutate(ctx, team, other.ID, 0, func(p *media.Project) error { p.Canvas.AssetIDs = []string{a.ID}; return nil }); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.PreviewCanvasExpiry(ctx, team, now.Add(2*time.Hour), time.Hour); err != nil || len(ids) != 0 {
		t.Fatal("referenced source was not protected")
	}
	if got, err := os.ReadFile(s.Blobs.Path(team, a.ID)); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("preview changed bytes")
	}
}
