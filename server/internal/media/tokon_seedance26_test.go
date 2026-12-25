package media

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestTokonSeedance26CatalogAndCapabilities(t *testing.T) {
	for _, tc := range []struct {
		upstream               string
		resolutions            []string
		images, videos, audios int
	}{
		{"doubao-seedance-2-6", []string{"720p", "1080p", "4k"}, 30, 10, 10},
		{"doubao-seedance-2-6-flash", []string{"720p", "1080p"}, 10, 5, 5},
	} {
		t.Run(tc.upstream, func(t *testing.T) {
			m := fixtureVideoModel()
			m.UpstreamModel, m.MaxDuration = tc.upstream, 30
			m.BillingUnit, m.PriceMicro, m.TokenPriceMicroPerMillion = BillingUnitToken, 0, 100_000_000
			m.GenerateAudio = true
			m.VideoReference = &VideoReferenceCapability{MaxDurationSeconds: 30, MaxImages: 8, MaxAudioSeconds: 30, TokenPriceMicroPerMillion: 50_000_000}
			for _, res := range []string{"480p", "720p", "1080p", "4k"} {
				tier := m
				tier.Resolutions = []string{res}
				if (ValidateModels([]Model{tier}) == nil) != slices.Contains(tc.resolutions, res) {
					t.Errorf("unexpected resolution admission: %s", res)
				}
			}
			for name, mutate := range map[string]func(*Model){
				"per second":     func(v *Model) { v.BillingUnit, v.TokenPriceMicroPerMillion, v.PriceMicro = BillingUnitSecond, 0, 1 },
				"unpriced video": func(v *Model) { v.VideoReference.TokenPriceMicroPerMillion, v.VideoReference.PriceMicro = 0, 1 },
				"long input":     func(v *Model) { v.VideoReference.MaxDurationSeconds = 31 },
				"short output":   func(v *Model) { v.MinDuration = 3 },
				"multiple tiers": func(v *Model) { v.Resolutions = []string{"720p", "1080p"} },
				"padded alias":   func(v *Model) { v.UpstreamModel += " " },
			} {
				bad, ref := m, *m.VideoReference
				bad.VideoReference = &ref
				mutate(&bad)
				if ValidateModels([]Model{bad}) == nil {
					t.Errorf("accepted %s", name)
				}
			}
			c := CanvasCapabilitiesFor(m)
			if c == nil || c.MaxImages != tc.images || c.MaxVideos != tc.videos || c.MaxAudios != tc.audios ||
				c.MaxTotalReferences != tc.images+tc.videos+tc.audios || c.MaxVideoSeconds != 30 || c.MaxAudioSeconds != 30 ||
				!c.AudioOnlyReference || !c.GenerateAudio || !c.ReturnLastFrame || PortraitModel(m) {
				t.Fatalf("unexpected capabilities: %+v", c)
			}
			if !slices.Equal(ModelAspectRatios(m), []string{"auto", "16:9", "4:3", "1:1", "3:4", "9:16", "21:9"}) {
				t.Fatal("incomplete ratios")
			}
			r := CanvasRequest{Kind: "video", ReferenceMode: "multimodal", Duration: 30, AssetIDs: make([]string, tc.images), VideoReferences: make([]CanvasVideoReference, tc.videos), AudioAssetIDs: make([]string, tc.audios)}
			if err := validateCanvasOptions(m, r); err != nil {
				t.Fatal(err)
			}
			r.AssetIDs = append(r.AssetIDs, "overflow")
			if validateCanvasOptions(m, r) == nil {
				t.Fatal("accepted too many references")
			}
			r.ReferenceMode, r.AssetIDs, r.AudioAssetIDs = "frames", []string{"frame"}, nil
			r.VideoReferences = r.VideoReferences[:1]
			if validateCanvasOptions(m, r) == nil {
				t.Fatal("accepted frames with reference video")
			}
			m.VideoReference = nil
			if CanvasCapabilitiesFor(m).MaxVideos != 0 {
				t.Fatal("advertised unpriced video input")
			}
		})
	}
}

func TestTokonSeedance26AudioReferenceWithoutVisualInput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		content, _ := body["content"].([]any)
		if len(content) != 2 || content[1].(map[string]any)["role"] != "reference_audio" || body["omni_reference_task_type"] != nil ||
			body["generate_audio"] != false || body["return_last_frame"] != true || body["watermark"] != false {
			t.Errorf("unexpected audio reference request: %+v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "task_audio"})
	}))
	defer server.Close()
	p := Provider{Adapter: "ark", BaseURL: server.URL, Client: server.Client()}
	audio, tail := false, true
	r := CanvasRequest{Kind: "video", ReferenceMode: "multimodal", Prompt: "follow the rhythm", AudioAssetIDs: []string{"audio"}, Resolution: "720p", Duration: 4, AspectRatio: "auto", GenerateAudio: &audio, ReturnLastFrame: &tail}
	for _, upstream := range []string{tokonSeedance26Model, tokonSeedance26FlashModel} {
		m := Model{Kind: "video", Adapter: "ark", UpstreamModel: upstream, GenerateAudio: true, Resolutions: []string{"720p"}, MinDuration: 4, MaxDuration: 30, BillingUnit: BillingUnitToken, TokenPriceMicroPerMillion: 1}
		id, err := p.CanvasMultimodalVideo(t.Context(), m, r, nil, nil, []string{"https://example.test/a.mp3"})
		if err != nil || id != "task_audio" {
			t.Fatalf("%s: id=%q err=%v", upstream, id, err)
		}
	}
}
