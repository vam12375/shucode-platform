package media

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArkSeedance25TaskParametersAcrossEntryPoints(t *testing.T) {
	for _, test := range []struct {
		name, entry, video, wantRatio string
		images                        []string
		wantReference                 bool
	}{
		{name: "text", entry: "canvas", wantRatio: "9:16"},
		{name: "first-frame", entry: "canvas", images: []string{"https://example.test/first.png"}, wantRatio: "adaptive"},
		{name: "production-frames", entry: "production", images: []string{"https://example.test/first.png", "https://example.test/last.png"}, wantRatio: "adaptive"},
		{name: "production-reference", entry: "production", images: []string{"https://example.test/product.png"}, video: "https://example.test/source.mp4", wantRatio: "9:16", wantReference: true},
		{name: "canvas-reference", entry: "canvas", images: []string{"https://example.test/product.png"}, video: "https://example.test/source.mp4", wantRatio: "9:16", wantReference: true},
		{name: "multimodal-images", entry: "multimodal", images: []string{"https://example.test/product.png"}, wantRatio: "9:16", wantReference: true},
		{name: "multimodal-video", entry: "multimodal", video: "https://example.test/source.mp4", wantRatio: "9:16", wantReference: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/contents/generations/tasks" {
					t.Errorf("unexpected endpoint: %s %s", r.Method, r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "task_fixture"})
			}))
			defer server.Close()
			provider := Provider{Adapter: "ark", BaseURL: server.URL, Client: server.Client()}
			model := Model{Kind: "video", Adapter: "ark", UpstreamModel: "doubao-seedance-2-5-260628", GenerateAudio: true, VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 30, MaxImages: 8, TokenPriceMicroPerMillion: 1}}
			request := CanvasRequest{Kind: "video", Prompt: "参考素材生成新视频", Resolution: "720p", AspectRatio: "9:16", Duration: 30}
			var id string
			var err error
			switch test.entry {
			case "production":
				id, err = provider.SubmitWithReferenceImages(context.Background(), model, Brief{Resolution: request.Resolution, AspectRatio: request.AspectRatio}, ShotPlan{Prompt: request.Prompt, Duration: request.Duration}, test.images, test.video)
			case "multimodal":
				request.ReferenceMode = "multimodal"
				var videos []string
				if test.video != "" {
					videos = []string{test.video}
				}
				id, err = provider.CanvasMultimodalVideo(context.Background(), model, request, test.images, videos, nil)
			default:
				id, err = provider.CanvasVideo(context.Background(), model, request, test.images, test.video)
			}
			if err != nil || id != "task_fixture" {
				t.Fatalf("id=%s err=%v", id, err)
			}
			if body["model"] != model.UpstreamModel || body["duration"] != float64(30) || body["ratio"] != test.wantRatio {
				t.Fatalf("parameters: %#v", body)
			}
			value, exists := body["omni_reference_task_type"]
			if exists != test.wantReference || test.wantReference && value != "reference" {
				t.Fatalf("task type=%v exists=%v", value, exists)
			}
		})
	}
}

func TestArkSeedance25TaskOptionsKeepOtherModelsUnchanged(t *testing.T) {
	for _, model := range []Model{
		{Adapter: "ark", UpstreamModel: "doubao-seedance-2-0-260128"},
		{Adapter: "toapis", UpstreamModel: "seedance-2-5"},
	} {
		body := map[string]any{"ratio": "9:16"}
		applyArkSeedanceTaskOptions(body, model, []string{"https://example.test/first.png"}, true)
		if len(body) != 1 || body["ratio"] != "9:16" {
			t.Fatalf("unexpected options for %s: %#v", model.UpstreamModel, body)
		}
	}
}

func TestTokonSeedanceUsesNeptuneParameters(t *testing.T) {
	for _, tc := range []struct{ upstream, resolution string }{
		{tokonSeedance25FlashModel, "480p"}, {tokonSeedance26Model, "4k"}, {tokonSeedance26FlashModel, "1080p"},
	} {
		t.Run(tc.upstream, func(t *testing.T) {
			testNeptuneParameters(t, tc.upstream, tc.resolution)
		})
	}
}

func testNeptuneParameters(t *testing.T, upstream, resolution string) {
	t.Helper()
	model := Model{Kind: "video", Adapter: "ark", UpstreamModel: upstream, GenerateAudio: true,
		Resolutions: []string{resolution}, MinDuration: 4, MaxDuration: 30}
	if tokonSeedance26(upstream) {
		model.BillingUnit, model.TokenPriceMicroPerMillion = BillingUnitToken, 100000000
	}
	for _, tc := range []struct {
		mode, ratio, role string
	}{
		{mode: "frames", ratio: "adaptive", role: "first_frame"},
		{mode: "multimodal", ratio: "9:16", role: "reference_image"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			p := Provider{BaseURL: "https://tokon.tech/v1", Adapter: "ark", Key: "fixture",
				Client: &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodPost || req.URL.String() != "https://tokon.tech/api/v3/contents/generations/tasks" || req.Header.Get("Authorization") != "Bearer fixture" {
						t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
					}
					var body struct {
						Model         string `json:"model"`
						Ratio         string `json:"ratio"`
						Resolution    string `json:"resolution"`
						Duration      int    `json:"duration"`
						GenerateAudio bool   `json:"generate_audio"`
						TaskType      string `json:"omni_reference_task_type"`
						Content       []struct {
							Role string `json:"role"`
						} `json:"content"`
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body.Model != model.UpstreamModel || body.Resolution != resolution || body.Duration != 30 || !body.GenerateAudio ||
						body.Ratio != tc.ratio || body.TaskType != "" || len(body.Content) != 2 || body.Content[1].Role != tc.role {
						t.Fatalf("unexpected Neptune request body: %+v", body)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"task_flash"}`))}, nil
				})}}
			r := CanvasRequest{Kind: "video", ReferenceMode: tc.mode, Prompt: "animate", Resolution: resolution, AspectRatio: "9:16", Duration: 30}
			images := []string{"https://example.test/frame.png"}
			var id string
			var err error
			if tc.mode == "multimodal" {
				id, err = p.CanvasMultimodalVideo(t.Context(), model, r, images, nil, nil)
			} else {
				id, err = p.CanvasVideo(t.Context(), model, r, images)
			}
			if err != nil || id != "task_flash" {
				t.Fatalf("submit: id=%q err=%v", id, err)
			}
		})
	}
}
