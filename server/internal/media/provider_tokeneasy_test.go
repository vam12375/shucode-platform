package media

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTokenEasyProviderCreateAndQuery(t *testing.T) {
	image := "https://example.test/reference.png"
	video := "https://example.test/reference.mp4"
	m := fixtureTokenEasyModel()
	for _, tc := range []struct {
		name  string
		mode  string
		roles []string
		call  func(Provider, CanvasRequest) (string, error)
	}{
		{"text", "frames", nil, func(p Provider, r CanvasRequest) (string, error) {
			return p.CanvasVideo(context.Background(), m, r, nil)
		}},
		{"first-frame", "frames", []string{"first_frame"}, func(p Provider, r CanvasRequest) (string, error) {
			return p.CanvasVideo(context.Background(), m, r, []string{image})
		}},
		{"references", "multimodal", []string{"reference_image", "reference_video"}, func(p Provider, r CanvasRequest) (string, error) {
			return p.CanvasMultimodalVideo(context.Background(), m, r, []string{image}, []string{video}, nil)
		}},
		{"reference-images", "multimodal", []string{"reference_image"}, func(p Provider, r CanvasRequest) (string, error) {
			return p.CanvasMultimodalVideo(context.Background(), m, r, []string{image}, nil, nil)
		}},
		{"production", "multimodal", []string{"reference_image", "reference_video"}, func(p Provider, r CanvasRequest) (string, error) {
			return p.SubmitWithReferenceImages(context.Background(), m, Brief{Resolution: r.Resolution, AspectRatio: r.AspectRatio, ReferenceMode: r.ReferenceMode}, ShotPlan{Prompt: r.Prompt, Duration: r.Duration}, []string{image}, video, "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing authorization")
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/maas/videos":
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					_, _ = w.Write([]byte(`{"id":"task_fixture"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/maas/videos/task_fixture":
					_, _ = w.Write([]byte(`{"id":"task_fixture","status":"succeeded","content":{"video_url":"https://example.test/result.mp4"},"usage":{"completion_tokens":108900,"total_tokens":108900}}`))
				default:
					t.Errorf("unexpected endpoint %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			p := Provider{Adapter: tokenEasyAdapter, BaseURL: srv.URL + "/v1", Key: "fixture", Client: srv.Client()}
			r := CanvasRequest{Kind: "video", ReferenceMode: tc.mode, Prompt: "fixture", Resolution: "720p", AspectRatio: "16:9", Duration: 5}
			id, err := tc.call(p, r)
			if err != nil || id != "task_fixture" {
				t.Fatalf("submit: id=%q err=%v", id, err)
			}
			if body["model"] != m.UpstreamModel || body["size"] != "720P" || body["duration"] != float64(5) {
				t.Fatalf("wrong task fields: %#v", body)
			}
			metadata, _ := body["metadata"].(map[string]any)
			extra, _ := body["extra"].(map[string]any)
			if metadata["ratio"] != "16:9" || metadata["watermark"] != false || extra["generate_audio"] != true || body["resolution"] != nil || body["generate_audio"] != nil {
				t.Fatalf("wrong option envelope: %#v", body)
			}
			if tc.name == "reference-images" && metadata["mode"] != "r2v" {
				t.Fatalf("missing reference-image mode: %#v", metadata)
			}
			content, _ := body["content"].([]any)
			if len(content) != 1+len(tc.roles) {
				t.Fatalf("wrong content: %#v", content)
			}
			for i, role := range tc.roles {
				item, _ := content[i+1].(map[string]any)
				if item["role"] != role {
					t.Fatalf("wrong content role: %#v", item)
				}
			}
			result, err := p.Query(context.Background(), id)
			if err != nil || result.Status != "succeeded" || result.Usage.CompletionTokens != 108900 || result.Content.VideoURL == "" {
				t.Fatalf("query result=%#v err=%v", result, err)
			}
		})
	}
}
