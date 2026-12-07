package apiapp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/media"
)

func TestRootReconciliationListsDeliveredCanvasVideoWithPendingUsage(t *testing.T) {
	f := newTenantFixture(t)
	ctx := t.Context()
	for _, pending := range []bool{true, false} {
		p := &media.Project{
			ID: uuid.NewString(), TeamID: f.team.ID, UserID: f.member.ID, Version: 1, Status: "completed",
			Canvas:    &media.CanvasRequest{Kind: "video"},
			Shots:     []media.Shot{{Status: "succeeded", Stage: "video", OutputAssetID: uuid.NewString(), UsagePending: pending}},
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}
		if err := f.deps.Media.Repo.Save(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.deps.Media.Repo.Index(ctx, media.ProjectKey(p.TeamID, p.ID)); err != nil {
			t.Fatal(err)
		}
		list := f.do("GET", "/console/api/media/projects", f.rootCookie, "")
		var response struct{ Data []media.Project }
		if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &response) != nil {
			t.Fatalf("invalid response: %d", list.Code)
		}
		found := false
		for _, item := range response.Data {
			if item.ID == p.ID {
				found = true
			}
		}
		if found != pending {
			t.Fatalf("usagePending=%v listed=%v", pending, found)
		}
	}
}
