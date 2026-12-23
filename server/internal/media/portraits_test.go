package media

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func roleFixture(t *testing.T, f *fixture) (*PortraitDirectory, string, *bool) {
	models, _ := f.s.Repo.Models(context.Background())
	active := true
	d := &PortraitDirectory{Grants: []PortraitGrant{{TeamID: f.team, GroupIDs: []string{"group-1"}, ModelIDs: []string{"v"}}}, Project: "demo", Provider: models[0].ProviderID, portraitCache: &portraitCache{
		read: func(ctx context.Context, action string, request map[string]any) (portraitPage, error) {
			if request["ProjectName"] != "demo" {
				t.Fatal("wrong project")
			}
			if action == "ListAssetGroups" {
				return portraitPage{Items: []portraitRecord{{Id: "group-1", Name: "剧组", GroupType: "AIGC", ProjectName: "demo"}}}, nil
			}
			if !active {
				return portraitPage{Items: []portraitRecord{}}, nil
			}
			return portraitPage{Items: []portraitRecord{{Id: "asset-one", Name: "夏", GroupId: "group-1", ProjectName: "demo", AssetType: "Image", Status: "Active"}, {Id: "asset-two", GroupId: "group-1", ProjectName: "demo", AssetType: "Image", Status: "Processing"}, {Id: "asset-three", GroupId: "group-1", ProjectName: "demo", AssetType: "Video", Status: "Active"}, {Id: "asset-four", GroupId: "group-2", ProjectName: "demo", AssetType: "Image", Status: "Active"}}}, nil
		}}}
	f.s.Portraits = &PortraitLibrary{fallback: d}
	list, err := d.List(context.Background(), f.team, false)
	if len(list) != 1 || err != nil || list[0].Name != "夏" || list[0].Group != "剧组" {
		t.Fatalf("invalid list %#v %v", list, err)
	}
	data, _ := json.Marshal(list)
	if strings.Contains(string(data), "asset-one") {
		t.Fatal("exposed upstream asset")
	}
	return d, list[0].Key, &active
}
func TestPortraitBinding(t *testing.T) {
	for _, batch := range []bool{false, true} {
		f := setup(t)
		ctx := context.Background()
		c := seedanceCanvasRequest(t, f)
		d, key, active := roleFixture(t, f)
		if list, _ := d.List(ctx, "stranger", true); len(list) != 0 {
			t.Fatal("cross tenant")
		}
		c.PortraitKey = key
		c.Prompt = "@主角 走向图片1"
		c.AssetIDs = []string{canvasReferenceAsset(t, f, "image", 0).ID}
		var p *Project
		if batch {
			r := batchParameters()
			r.Kind = "video"
			r.Duration = 5
			r.Resolution = "720p"
			r.ModelID = "v"
			r.PortraitKey = key
			bad := r
			bad.PortraitKey = strings.Repeat("1", 64)
			if _, err := f.s.QuoteBatch(ctx, f.team, bad); err == nil {
				t.Fatal("foreign portrait")
			}
			p = createBatch(t, f, r, nil)
		} else {
			bad := c
			bad.ReferenceMode = "frames"
			if _, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), bad); err == nil {
				t.Fatal("frames accepted")
			}
			var err error
			p, err = f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), c)
			if err != nil {
				t.Fatal(err)
			}
		}
		if p.PortraitName != "夏" || p.PortraitGroup != "剧组" {
			t.Fatal("role missing from usage")
		}
		f.s.Tick(ctx)
		f.requestMu.Lock()
		if len(f.requestBodies) != 1 {
			t.Fatalf("no submission: %+v", current(t, f, p))
		}
		content := f.requestBodies[0]["content"].([]any)
		f.requestMu.Unlock()
		last := content[len(content)-1].(map[string]any)
		if last["role"] != "reference_image" || last["image_url"].(map[string]any)["url"] != "asset://asset-one" {
			t.Fatal(content)
		}
		prompt := content[0].(map[string]any)["text"].(string)
		if !batch && (len(content) != 3 || prompt != "图片2 走向图片1") || batch && (len(content) != 2 || !strings.Contains(prompt, "图片1") || !strings.Contains(prompt, "original")) {
			t.Fatal(content)
		}
		*active = false
		if _, err := d.List(ctx, f.team, true); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), c); err == nil {
			t.Fatal("revoked role")
		}
		if !batch {
			if _, err := f.s.CreateCanvas(ctx, f.team, f.user, "", p.ID, c); err != nil {
				t.Fatal("lost replay", err)
			}
		}
	}
}

func TestPortraitRejectsProxyBeforeAdmission(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	c := seedanceCanvasRequest(t, f)
	d, key, _ := roleFixture(t, f)
	d.official = true
	c.PortraitKey = key
	if _, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), c); !errors.Is(err, ErrPortrait) {
		t.Fatalf("proxy admission error %v", err)
	}
}

func TestPortraitPagingFailsClosed(t *testing.T) {
	f := setup(t)
	seedanceCanvasRequest(t, f)
	d, _, _ := roleFixture(t, f)
	prior := d.read
	broken := false
	d.read = func(ctx context.Context, action string, r map[string]any) (portraitPage, error) {
		if action == "ListAssets" {
			if r["NextToken"] == nil {
				return portraitPage{Items: []portraitRecord{}, NextToken: "more"}, nil
			}
			if r["NextToken"] != "more" {
				t.Fatal("token missing")
			}
			if broken {
				return portraitPage{}, errors.New("upstream")
			}
		}
		return prior(ctx, action, r)
	}
	if list, err := d.List(context.Background(), f.team, true); err != nil || len(list) != 1 {
		t.Fatal(err, list)
	}
	broken = true
	if list, err := d.List(context.Background(), f.team, true); err == nil || len(list) > 0 {
		t.Fatal("partial result")
	}
	if list, err := d.List(context.Background(), f.team, false); err == nil || len(list) > 0 {
		t.Fatal("stale")
	}
}

func TestPortraitGrantsAndQueuedRevocation(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	c := seedanceCanvasRequest(t, f)
	d, key, _ := roleFixture(t, f)
	grants := []PortraitGrant{{TeamID: f.team, GroupIDs: []string{"group-1"}, ModelIDs: []string{"v"}}, {TeamID: "other", GroupIDs: []string{"group-1"}, ModelIDs: []string{"w"}}}
	d.Grants = grants
	other, err := d.List(ctx, "other", false)
	if err != nil || len(other) != 1 || other[0].Key == key {
		t.Fatal("per-team keys")
	}
	models, _ := f.s.Repo.Models(ctx)
	if d.Supports("other", models[0]) {
		t.Fatal("wrong model")
	}
	c.PortraitKey = key
	p, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), c)
	if err != nil {
		t.Fatal(err)
	}
	d.Grants = grants[1:]
	f.s.Tick(ctx)
	if f.submits.Load() != 0 || current(t, f, p).Shots[0].Error != ErrPortrait.Error() {
		t.Fatal("revoked request submitted")
	}
	if _, err := f.s.CreateCanvas(ctx, f.team, f.user, "", p.ID, c); err != nil {
		t.Fatal("lost accepted request", err)
	}
}
