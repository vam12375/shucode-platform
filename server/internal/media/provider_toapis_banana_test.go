package media

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func bananaProviderSKU(task, resolution string) Model {
	m := toapisImageModel("gemini-nano-banana-3", resolution)
	m.ImageTask = task
	return m
}

func TestNanoBanana3ProviderSKUs(t *testing.T) {
	ratios := []string{"auto", "1:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9", "1:4", "4:1", "1:8", "8:1"}
	for task, tiers := range map[string][]string{
		"":             {"1K", "2K", "4K", "8K"},
		"layer":        {"1K", "2K", "4K", "8K"},
		"svg_layering": {"1K", "2K"},
		"upscale":      {"2K", "4K", "8K"},
		"unknown":      nil,
	} {
		for _, resolution := range []string{"1K", "2K", "3K", "4K", "8K", "8k"} {
			m := bananaProviderSKU(task, resolution)
			if !slices.Contains(tiers, resolution) {
				if ValidateModels([]Model{m}) == nil || len(ImageResolutions(m)) != 0 {
					t.Fatalf("invalid model accepted: %s/%s", task, resolution)
				}
				continue
			}
			if err := ValidateModels([]Model{m}); err != nil || !slices.Equal(ImageResolutions(m), []string{resolution}) || MaxReferenceImages(m) != 14 || firstFrameResolution(m) != resolution {
				t.Fatalf("invalid capability: %s/%s err=%v", task, resolution, err)
			}
			want := ratios
			if task == "upscale" {
				want = []string{"auto"}
			}
			got := ModelAspectRatios(m)
			if len(got) != len(want) {
				t.Fatalf("%s ratios %v", task, got)
			}
			for _, ratio := range want {
				if !slices.Contains(got, ratio) {
					t.Fatalf("%s missing %s", task, ratio)
				}
			}
		}
	}
	for _, upstream := range []string{"gemini-nano-banana-3-official", "gemini-nano-banana-3-vip", "gpt-image-2"} {
		m := bananaProviderSKU("layer", "1K")
		m.UpstreamModel = upstream
		if ValidateModels([]Model{m}) == nil {
			t.Fatalf("unrelated model accepted: %s", upstream)
		}
	}
}

func TestNanoBanana3ProviderSubmit(t *testing.T) {
	refs := []string{"https://media.example.test/a.png"}
	many := make([]string, 14)
	for i := range many {
		many[i] = fmt.Sprintf("https://media.example.test/%d.jpg", i)
	}
	for _, tc := range []struct {
		name, task, resolution, ratio, prompt string
		images                                []string
		options                               *ImageOptions
		fields                                map[string]any
	}{
		{"generate", "", "8K", "8:1", "panorama", nil, nil, map[string]any{
			"size": "8:1", "prompt": "panorama", "metadata": map[string]any{"resolution": "8K"},
		}},
		{"edit", "", "4K", "auto", "edit", many, &ImageOptions{Background: "opaque", OutputFormat: "JPG", Grounding: "web_image", ThinkingLevel: "minimal", MediaResolution: "ultra_high"}, map[string]any{
			"size": "auto", "prompt": "edit", "image_urls": many, "background": "opaque", "output_format": "jpeg",
			"metadata": map[string]any{"resolution": "4K", "grounding": "web_image", "thinkingConfig": map[string]any{"thinkingLevel": "min"}, "media_resolution": "ultra_high"},
		}},
		{"cutout", "", "2K", "auto", "cutout", refs, &ImageOptions{Background: "transparent"}, map[string]any{
			"size": "auto", "prompt": "cutout", "image_urls": refs, "background": "transparent", "metadata": map[string]any{"resolution": "2K"},
		}},
		{"layer", "layer", "8K", "1:4", "layers", nil, &ImageOptions{Background: "transparent", Grounding: "web", ThinkingLevel: "high"}, map[string]any{
			"task": "layer", "size": "1:4", "prompt": "layers", "background": "transparent",
			"metadata": map[string]any{"resolution": "8K", "grounding": "web", "thinkingConfig": map[string]any{"thinkingLevel": "high"}},
		}},
		{"split", "layer", "1K", "auto", "split", many, &ImageOptions{Grounding: "image", OutputFormat: "png", MediaResolution: "low"}, map[string]any{
			"task": "layer", "size": "auto", "prompt": "split", "image_urls": many, "output_format": "png",
			"metadata": map[string]any{"resolution": "1K", "grounding": "image", "media_resolution": "low"},
		}},
		{"vector", "svg_layering", "2K", "4:1", "poster", nil, &ImageOptions{Background: "auto", OutputFormat: "svg", ThinkingLevel: "medium"}, map[string]any{
			"task": "svg_layering", "size": "4:1", "prompt": "poster", "background": "auto", "output_format": "svg",
			"metadata": map[string]any{"resolution": "2K", "thinkingConfig": map[string]any{"thinkingLevel": "medium"}},
		}},
		{"vector-edit", "svg_layering", "1K", "auto", "", many, &ImageOptions{MediaResolution: "high"}, map[string]any{
			"task": "svg_layering", "size": "auto", "image_urls": many, "metadata": map[string]any{"resolution": "1K", "media_resolution": "high"},
		}},
		{"upscale", "upscale", "8K", "auto", "", many, &ImageOptions{OutputFormat: "jpeg", Grounding: "none"}, map[string]any{
			"task": "upscale", "image_urls": many, "output_format": "jpeg", "metadata": map[string]any{"resolution": "8K"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fields["model"], tc.fields["n"], tc.fields["response_format"] = "gemini-nano-banana-3", 1, "url"
			want, _ := json.Marshal(tc.fields)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != "POST" || req.URL.Path != "/proxy/v1/images/generations" || req.Header.Get("Content-Type") != "application/json" || req.Header.Get("Authorization") != "Bearer fixture" {
					t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				got, _ := json.Marshal(body)
				if string(got) != string(want) {
					t.Errorf("submission %s want %s", got, want)
				}
				_, _ = fmt.Fprint(w, `{"id":"tsk_img_1","status":"queued"}`)
			}))
			defer server.Close()
			p := Provider{Adapter: "toapis", BaseURL: server.URL + "/proxy/v1", Key: "fixture", Client: server.Client()}
			r := CanvasRequest{Kind: "image", Count: 1, Prompt: tc.prompt, Resolution: tc.resolution, AspectRatio: tc.ratio, ImageOptions: tc.options}
			var snapshot ImageOptions
			if tc.options != nil {
				snapshot = *tc.options
			}
			got, err := p.SubmitCanvasImage(t.Context(), bananaProviderSKU(tc.task, tc.resolution), r, tc.images)
			if err != nil || got.TaskID != "tsk_img_1" || got.URL != "" || tc.options != nil && *tc.options != snapshot {
				t.Fatalf("submission=%+v err=%v options=%+v", got, err, tc.options)
			}
		})
	}
}

func TestNanoBanana3ProviderRejectsInvalidSubmissions(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	p := Provider{Adapter: "toapis", BaseURL: server.URL, Client: server.Client()}
	for _, tc := range []struct {
		task, prompt, ratio string
		images              int
		o                   ImageOptions
	}{
		{"", "  ", "1:1", 1, ImageOptions{}},
		{"", "edit", "9:21", 1, ImageOptions{}},
		{"", "edit", "1024x1024", 1, ImageOptions{}},
		{"", "edit", "auto", 15, ImageOptions{}},
		{"", "edit", "auto", 1, ImageOptions{Background: "transparent", OutputFormat: "jpg"}},
		{"", "edit", "auto", 1, ImageOptions{OutputFormat: "svg"}},
		{"", "edit", "auto", 1, ImageOptions{OutputFormat: "webp"}},
		{"", "edit", "auto", 1, ImageOptions{Grounding: "google"}},
		{"", "edit", "auto", 1, ImageOptions{ThinkingLevel: "low"}},
		{"", "edit", "auto", 1, ImageOptions{MediaResolution: "max"}},
		{"", "edit", "auto", 1, ImageOptions{MaxImages: 2}},
		{"", "edit", "auto", 1, ImageOptions{LayerDecomposition: true}},
		{"", "edit", "auto", 1, ImageOptions{Size: "1:1"}},
		{"", "edit", "auto", 1, ImageOptions{TextRecognition: true}},
		{"layer", "split", "auto", 1, ImageOptions{OutputFormat: "jpeg"}},
		{"layer", "", "auto", 1, ImageOptions{}},
		{"svg_layering", "", "auto", 0, ImageOptions{}},
		{"svg_layering", "", "auto", 1, ImageOptions{OutputFormat: "png"}},
		{"svg_layering", "poster", "auto", 0, ImageOptions{Background: "transparent"}},
		{"svg_layering", "", "auto", 1, ImageOptions{Grounding: "web"}},
		{"svg_layering", "", "auto", 1, ImageOptions{MediaResolution: "ultra_high"}},
		{"upscale", "", "auto", 0, ImageOptions{}},
		{"upscale", "", "1:1", 1, ImageOptions{}},
		{"upscale", "upscale", "auto", 1, ImageOptions{}},
		{"upscale", "", "auto", 1, ImageOptions{Background: "auto"}},
		{"upscale", "", "auto", 1, ImageOptions{Grounding: "web"}},
		{"upscale", "", "auto", 1, ImageOptions{ThinkingLevel: "auto"}},
		{"upscale", "", "auto", 1, ImageOptions{MediaResolution: "high"}},
	} {
		r := CanvasRequest{Prompt: tc.prompt, AspectRatio: tc.ratio, Resolution: "2K", ImageOptions: &tc.o}
		refs := make([]string, tc.images)
		for i := range refs {
			refs[i] = fmt.Sprintf("https://media.example.test/%d.png", i)
		}
		if _, err := p.SubmitCanvasImage(t.Context(), bananaProviderSKU(tc.task, "2K"), r, refs); err != ErrInvalid {
			t.Fatalf("unexpected result for %+v err=%v", tc, err)
		}
	}
	for _, ref := range []string{"data:image/png;base64,A", "https://user:pass@example.test/a.png", "asset://a"} {
		if _, err := p.SubmitImage(t.Context(), bananaProviderSKU("", "8K"), "edit", ref); err != ErrInvalid {
			t.Fatalf("invalid URL accepted, err=%v", err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid submission reached upstream")
	}
}

func TestNanoBanana3ProviderQuery(t *testing.T) {
	const (
		a   = `{"url":"https://media.example.test/a.png","size":"512x768"}`
		b   = `{"url":"https://media.example.test/b.png","size":"1024x768","output_format":"png"}`
		svg = `{"url":"https://media.example.test/v.svg","output_format":"svg"}`
		jpg = `{"url":"https://media.example.test/c.jpg","size":"2048x1536","output_format":"jpg"}`
	)
	for _, tc := range []struct {
		name, task, items, usage string
		want                     []ImageOutput
	}{
		{"multi", "", a + "," + b, `,"usage":{"charge_type":"per_image","results":2}`, []ImageOutput{
			{ResultURL: "https://media.example.test/a.png", Width: 512, Height: 768},
			{ResultURL: "https://media.example.test/b.png", Width: 1024, Height: 768, OutputFormat: "png"},
		}},
		{"svg", "svg_layering", svg + "," + b, "", []ImageOutput{
			{ResultURL: "https://media.example.test/v.svg", Width: 1024, Height: 768, OutputFormat: "svg"},
			{ResultURL: "https://media.example.test/b.png", Width: 1024, Height: 768, OutputFormat: "png"},
		}},
		{"upscale-partial", "upscale", jpg, `,"usage":{"charge_type":"per_image","results":1}`, []ImageOutput{
			{ResultURL: "https://media.example.test/c.jpg", Width: 2048, Height: 1536, OutputFormat: "jpeg"},
		}},
		{"layers", "layer", b + "," + a, "", []ImageOutput{
			{ResultURL: "https://media.example.test/b.png", Width: 1024, Height: 768, OutputFormat: "png"},
			{ResultURL: "https://media.example.test/a.png", Width: 512, Height: 768, OutputFormat: "png"},
		}},
		{"missing", "", "", "", nil},
		{"overflow", "layer", strings.Repeat(b+",", 30) + a, "", nil},
		{"invalid-url", "layer", a + `,{"url":"asset://private","size":"64x64"}`, "", nil},
		{"invalid-size", "", `{"url":"https://media.example.test/a.png","size":"1:1"}`, "", nil},
		{"invalid-format", "layer", jpg, "", nil},
		{"svg-reversed", "svg_layering", b + "," + svg, "", nil},
		{"svg-missing-preview", "svg_layering", svg, "", nil},
		{"svg-as-bitmap", "", svg + "," + b, "", nil},
		{"usage-mismatch", "", a, `,"usage":{"charge_type":"per_image","results":2}`, nil},
		{"upscale-overflow", "upscale", a + "," + b + "," + jpg, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1/images/generations/tsk_img_1" {
					t.Errorf("unexpected query %s %s", r.Method, r.URL.Path)
				}
				_, _ = fmt.Fprintf(w, `{"id":"tsk_img_1","status":"completed","result":{"type":"image","data":[%s]}%s}`, tc.items, tc.usage)
			}))
			defer server.Close()
			p := Provider{Adapter: "toapis", BaseURL: server.URL, Client: server.Client()}
			got, err := p.QueryCanvasImage(t.Context(), "tsk_img_1", bananaProviderSKU(tc.task, "2K"), CanvasRequest{AssetIDs: []string{"a", "b"}})
			if tc.want == nil {
				if err == nil || len(got.Outputs) != 0 || got.URL != "" {
					t.Fatalf("invalid output accepted %+v", got)
				}
				return
			}
			primary := 0
			if tc.task == "svg_layering" {
				primary = 1
			}
			if err != nil || got.Status != "succeeded" || got.URL != tc.want[primary].ResultURL || !reflect.DeepEqual(got.Outputs, tc.want) {
				t.Fatalf("got %+v err=%v, want %+v", got, err, tc.want)
			}
		})
	}
}
