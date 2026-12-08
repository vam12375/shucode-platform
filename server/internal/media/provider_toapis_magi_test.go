package media

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func toapisMagiFixtureModel() Model {
	return Model{
		ID: "toapis-magi-2-1080p", Name: "ToAPIs MAGI-2 1080p", Kind: "video",
		ProviderID: "toapis", Adapter: "toapis", UpstreamModel: "magi-2", Resolutions: []string{"1080p"},
		MinDuration: 4, MaxDuration: 30, BillingUnit: BillingUnitSecond,
		PriceMicro: 50_000_000, CostMicro: 20_000_000, GenerateAudio: true, PriceVersion: "v1",
		VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 30, MaxImages: 10, MaxSegments: 1, MaxAudioSeconds: 30, PriceMicro: 50_000_000, CostMicro: 20_000_000},
	}
}

func TestToAPIsMagiCapabilities(t *testing.T) {
	m := toapisMagiFixtureModel()
	if err := ValidateModels([]Model{m}); err != nil {
		t.Fatalf("ValidateModels() = %v", err)
	}
	if got := ModelAspectRatios(m); !slices.Equal(got, fixedVideoRatios) {
		t.Fatalf("ratios = %v, want %v", got, fixedVideoRatios)
	}
	c := CanvasCapabilitiesFor(m)
	if c == nil || c.MaxImages != 10 || c.MaxVideos != 5 || c.MaxAudios != 5 || c.MaxVideoSeconds != 30 || c.MaxAudioSeconds != 30 {
		t.Fatalf("capabilities = %#v", c)
	}
	for name, mutate := range map[string]func(*Model){
		"wrong-resolution": func(m *Model) { m.Resolutions = []string{"720p"} },
		"wrong-unit":       func(m *Model) { m.BillingUnit = BillingUnitRequest },
		"short-range":      func(m *Model) { m.MinDuration = 3 },
		"long-range":       func(m *Model) { m.MaxDuration = 31 },
		"too-many-images":  func(m *Model) { m.VideoReference.MaxImages = 11 },
		"audio-reference":  func(m *Model) { m.VideoReference.MaxAudioSeconds = 31 },
	} {
		t.Run(name, func(t *testing.T) {
			bad := m
			bad.VideoReference = &*m.VideoReference
			mutate(&bad)
			if ValidateModels([]Model{bad}) == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestToAPIsMagiRequestModes(t *testing.T) {
	m := toapisMagiFixtureModel()
	for _, tc := range []struct {
		name  string
		call  func(Provider) (string, error)
		check func(*testing.T, map[string]any)
	}{
		{
			name: "text",
			call: func(p Provider) (string, error) {
				return p.CanvasVideo(context.Background(), m, CanvasRequest{Prompt: "text", Resolution: "1080p", AspectRatio: "16:9", Duration: 5}, nil)
			},
			check: func(t *testing.T, body map[string]any) {
				if body["video_generation_mode"] != "text_to_video" {
					t.Fatalf("body = %#v", body)
				}
				for _, key := range []string{"image_urls", "last_frame_url", "video_urls", "audio_urls"} {
					if _, ok := body[key]; ok {
						t.Fatalf("unexpected %s in text body: %#v", key, body)
					}
				}
			},
		},
		{
			name: "first-last",
			call: func(p Provider) (string, error) {
				seed, audio := int64(0), false
				r := CanvasRequest{ReferenceMode: "frames", Prompt: "frames", Resolution: "1080p", AspectRatio: "16:9", Duration: 5, Seed: &seed, GenerateAudio: &audio}
				return p.CanvasVideo(context.Background(), m, r, []string{"https://example.test/first.jpg", "https://example.test/last.jpg"})
			},
			check: func(t *testing.T, body map[string]any) {
				if body["video_generation_mode"] != "first_frame_image_to_video" || body["aspect_ratio"] != "16:9" || body["seed"] != float64(0) || body["generate_audio"] != false {
					t.Fatalf("body = %#v", body)
				}
				images := body["image_urls"].([]any)
				if len(images) != 1 || images[0] != "https://example.test/first.jpg" || body["last_frame_url"] != "https://example.test/last.jpg" {
					t.Fatalf("body = %#v", body)
				}
			},
		},
		{
			name: "multimodal",
			call: func(p Provider) (string, error) {
				r := CanvasRequest{ReferenceMode: "multimodal", Prompt: "references", Resolution: "1080p", AspectRatio: "9:16", Duration: 5}
				return p.CanvasMultimodalVideo(context.Background(), m, r, []string{"https://example.test/ref.jpg"}, []string{"https://example.test/ref.mp4"}, []string{"https://example.test/ref.wav"})
			},
			check: func(t *testing.T, body map[string]any) {
				if body["video_generation_mode"] != "reference_to_video" || body["aspect_ratio"] != "9:16" {
					t.Fatalf("body = %#v", body)
				}
				for _, key := range []string{"image_urls", "video_urls", "audio_urls"} {
					if values, ok := body[key].([]any); !ok || len(values) != 1 {
						t.Fatalf("%s = %#v", key, body[key])
					}
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/videos/generations" {
					t.Errorf("path = %s", r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				_, _ = w.Write([]byte(`{"id":"tsk_vid_magi_fixture","status":"queued"}`))
			}))
			defer server.Close()
			p := Provider{BaseURL: server.URL + "/v1", Adapter: "toapis", Key: "fixture", Client: server.Client()}
			if id, err := tc.call(p); err != nil || id != "tsk_vid_magi_fixture" {
				t.Fatalf("submit id=%s err=%v", id, err)
			}
			for _, key := range []string{"watermark", "return_last_frame", "image_with_roles", "metadata", "ratio"} {
				if _, exists := body[key]; exists {
					t.Errorf("unexpected field %s", key)
				}
			}
			tc.check(t, body)
		})
	}
}

func TestToAPIsMagiQueryOutputSeconds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"tsk_vid_magi_fixture","status":"completed","billing":{"status":"settled"},"result":{"type":"video","data":[{"url":"https://example.test/result.mp4"}]},"usage":{"charge_type":"per_second","output_seconds":7}}`))
	}))
	defer server.Close()
	result, err := (Provider{BaseURL: server.URL + "/v1", Adapter: "toapis", Client: server.Client()}).Query(context.Background(), "tsk_vid_magi_fixture")
	if err != nil || result.Status != "succeeded" || result.BillingStatus != "settled" || result.Usage.ChargeType != "per_second" || result.Usage.OutputSeconds != 7 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestToAPIsMagiWorkerWaitsForSettlementAndChargesActualSeconds(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	var err error
	f.video, err = os.ReadFile("testdata/blue.mp4")
	if err != nil {
		t.Fatal(err)
	}
	m := toapisMagiFixtureModel()
	raw, err := json.Marshal([]Model{m})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	var submits, queries atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			submits.Add(1)
			fmt.Fprint(w, `{"id":"task-magi","status":"queued"}`)
			return
		}
		if queries.Add(1) == 1 {
			fmt.Fprintf(w, `{"id":"task-magi","status":"completed","result":{"type":"video","data":[{"url":%q}]},"billing":{"status":"pending"}}`, f.server.URL+"/result.mp4")
			return
		}
		fmt.Fprintf(w, `{"id":"task-magi","status":"completed","result":{"type":"video","data":[{"url":%q}]},"billing":{"status":"settled"},"usage":{"charge_type":"per_second","output_seconds":4}}`, f.server.URL+"/result.mp4")
	}))
	defer upstream.Close()
	f.s.Provider = func(context.Context, Model) (Provider, error) {
		return Provider{Adapter: "toapis", BaseURL: upstream.URL, Client: upstream.Client()}, nil
	}
	req := CanvasRequest{
		Kind: "video", ModelID: m.ID, ReferenceMode: "frames", Prompt: "slow pan",
		Resolution: "1080p", AspectRatio: "16:9", Duration: 5, Count: 1,
		ExpectedQuoteMicro: 5 * m.PriceMicro, BoardID: "board", NodeID: "node", WorkspacePath: "/fixture",
	}
	project, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), req)
	if err != nil {
		t.Fatal(err)
	}
	tickQuery := func() {
		t.Helper()
		project = current(t, f, project)
		if _, err := f.s.Mutate(ctx, f.team, project.ID, project.Version, func(v *Project) error {
			v.Shots[0].VideoNextQueryAt = time.Time{}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		f.s.Tick(ctx)
	}
	f.s.Tick(ctx)
	f.s.Tick(ctx)
	if submits.Load() != 1 || queries.Load() != 0 {
		t.Fatalf("submission timing: %d posts, %d polls", submits.Load(), queries.Load())
	}
	tickQuery()
	project = current(t, f, project)
	if project.Shots[0].Status != "video_running" || project.ChargedMicro != 0 || queries.Load() != 1 {
		t.Fatalf("pending upstream billing: %+v", project.Shots[0])
	}
	tickQuery()
	for range 4 {
		f.s.Tick(ctx)
	}
	project = current(t, f, project)
	usage, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
	if err != nil || len(usage) != 1 || usage[0].CreditsMicro != 4*m.PriceMicro ||
		usage[0].PriceSnapshot == nil || usage[0].PriceSnapshot.Sale.Quantity != 4 {
		t.Fatalf("wrong actual-second usage: %+v %v", usage, err)
	}
	if project.Status != "completed" || project.OutputAssetID == "" || project.ChargedMicro != 4*m.PriceMicro || submits.Load() != 1 || queries.Load() != 2 {
		t.Fatalf("wrong terminal state: %s, asset=%q, charged=%d, %d posts, %d polls", project.Status, project.OutputAssetID, project.ChargedMicro, submits.Load(), queries.Load())
	}
}
