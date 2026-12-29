package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func bananaReference(t *testing.T, f *fixture, width, height int) Asset {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	id, n, err := f.s.Blobs.Put(f.team, &b, MaxUpload)
	if err != nil {
		t.Fatal(err)
	}
	a := Asset{ID: id, Kind: "image", Name: "fixture.png", Mime: "image/png", Size: n}
	if err = f.s.Repo.AddAsset(context.Background(), f.team, a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestBananaCanvasDeliveryAndFrozenPricing(t *testing.T) {
	for _, tc := range []struct {
		task                   string
		inputs, quote, outputs int
	}{
		{"", 0, 1, 3}, {"layer", 1, 4, 2}, {"svg_layering", 1, 2, 2}, {"upscale", 14, 14, 14},
	} {
		t.Run("mode_"+tc.task, func(t *testing.T) {
			ctx := context.Background()
			f := setup(t)
			r := canvasRequest(t, f)
			m := toapisImageModel(nanoBanana3Model, "2K")
			m.CostMicro = 52
			m.ImageTask = tc.task
			raw, _ := json.Marshal([]Model{m})
			if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
				t.Fatal(err)
			}
			for range tc.inputs {
				r.AssetIDs = append(r.AssetIDs, bananaReference(t, f, 4, 4).ID)
			}
			r.AspectRatio = "auto"
			r.Count = 1
			if tc.task == "svg_layering" || tc.task == "upscale" {
				r.Prompt = ""
			}
			if tc.task == "layer" {
				r.ImageOptions = &ImageOptions{Background: "transparent", Grounding: "web_image", ThinkingLevel: "high"}
			}
			r.ExpectedQuoteMicro = int64(tc.quote) * m.PriceMicro
			var posts, queries atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == "POST" {
					posts.Add(1)
					var in struct {
						Task   string
						Images []string `json:"image_urls"`
					}
					if json.NewDecoder(req.Body).Decode(&in) != nil || in.Task != tc.task || len(in.Images) != tc.inputs {
						t.Error("wrong submitted mode or reference count")
					}
					for i, u := range in.Images {
						if !strings.Contains(u, r.AssetIDs[i]) {
							t.Error("reference order")
						}
					}
					fmt.Fprint(w, `{"id":"task_image","status":"queued"}`)
					return
				}
				if req.URL.Path == "/vector" {
					fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg"><g id="layer"><path d="M1 1"/></g></svg>`)
					return
				}
				queries.Add(1)
				items := make([]map[string]string, tc.outputs)
				for i := range items {
					items[i] = map[string]string{"url": fmt.Sprintf("%s/result.png?n=%d", f.server.URL, i), "size": "1x1", "output_format": "png"}
				}
				if tc.task == "svg_layering" {
					items[0] = map[string]string{"url": "http://" + req.Host + "/vector", "output_format": "svg"}
				}
				json.NewEncoder(w).Encode(map[string]any{"id": "task_image", "status": "completed", "usage": map[string]any{"charge_type": "per_image", "results": tc.outputs}, "result": map[string]any{"type": "image", "data": items}})
			}))
			defer server.Close()
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{Adapter: "toapis", BaseURL: server.URL, Client: server.Client()}, nil
			}
			bad := r
			bad.ExpectedQuoteMicro++
			if _, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), bad); err == nil {
				t.Fatal("accepted wrong quote")
			}
			p, err := f.s.CreateCanvas(ctx, f.team, f.user, "device", uuid.NewString(), r)
			if err != nil {
				t.Fatal(err)
			}
			f.s.Tick(ctx)
			p = forceImageQueryDue(t, &toapisImageFixture{fixture: f}, p)
			f.s.Tick(ctx)
			p = current(t, f, p)
			if len(p.Shots[0].ImageOutputs) != tc.outputs || p.Shots[0].Status != "image_generated" {
				t.Fatalf("bad polling %+v", p.Shots[0])
			}
			if data, _ := json.Marshal(p.View()); bytes.Contains(data, []byte("resultUrl")) || bytes.Contains(data, []byte("task_image")) {
				t.Fatal("provider details leaked")
			}
			f.s.Tick(ctx)
			restarted := *f.s
			restarted.WorkerID = uuid.NewString()
			f.s = &restarted
			changed := m
			changed.PriceMicro *= 5
			raw, _ = json.Marshal([]Model{changed})
			if err = f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
				t.Fatal(err)
			}
			for range tc.outputs + 8 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			shot := p.Shots[0]
			if p.Status != "completed" || p.ChargedMicro != int64(tc.outputs)*m.PriceMicro || posts.Load() != 1 || queries.Load() != 1 || len(generatedArchiveSources(*p)) != tc.outputs {
				t.Fatalf("delivery=%+v posts=%d queries=%d", shot, posts.Load(), queries.Load())
			}
			primary := 0
			if tc.task == "svg_layering" {
				primary = 1
			}
			if shot.OutputAssetID != shot.ImageOutputs[primary].AssetID {
				t.Fatal("wrong primary asset")
			}
			for i, out := range shot.ImageOutputs {
				a, err := f.s.Repo.AssetByID(ctx, f.team, out.AssetID, false)
				if err != nil || a == nil || a.Width != 1 || a.Height != 1 || a.Checksum == "" {
					t.Fatalf("missing %d", i)
				}
				if tc.task == "svg_layering" && i == 0 && (a.Mime != "image/svg+xml" || f.s.Blobs.WithPreviewURL(f.team, *a).ThumbnailURL != "") {
					t.Fatal("invalid SVG delivery")
				}
			}
			usage, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
			if err != nil || len(usage) != 1 || usage[0].PriceSnapshot == nil || usage[0].PriceSnapshot.Sale.Quantity != int64(tc.outputs) || *usage[0].PriceSnapshot.Cost.EstimatedMicro != int64(tc.outputs)*m.CostMicro || usage[0].CreditsMicro != p.ChargedMicro {
				t.Fatalf("usage=%+v, err=%v", usage, err)
			}
		})
	}
}

func TestBanana8KUpscaleChecksActualPixels(t *testing.T) {
	f := setup(t)
	m := toapisImageModel(nanoBanana3Model, "8K")
	m.ImageTask = "upscale"
	for _, width := range []int{2048, 2049} {
		a := bananaReference(t, f, width, 1024)
		a.Width, a.Height = 9999, 9999
		if err := f.s.validateBananaReference(context.Background(), f.team, m, a); (err == nil) != (width == 2049) {
			t.Fatalf("width=%d err=%v", width, err)
		}
	}
}

func TestBananaVectorAttachment(t *testing.T) {
	for _, bad := range []string{"<html/>", "<svg>", "<svg/><svg/>", `<svg onload="run()"/>`, `<svg><script/></svg>`, `<svg><image href="https://cdn.example.test/file"/></svg>`} {
		if validSVGDocument(strings.NewReader(bad)) {
			t.Fatalf("accepted %s", bad)
		}
	}
}
