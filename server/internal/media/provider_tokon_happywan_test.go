package media

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonHappyWanSubmitAndPollUsesDashScope(t *testing.T) {
	const (
		submitURL = "https://tokon.tech/api/v1/services/aigc/video-generation/video-synthesis"
		queryURL  = "https://tokon.tech/api/v1/tasks/task-happywan"
		videoURL  = "https://cdn.tokon.tech/sample.mp4?signature=fixture"
		lastFrame = "https://cdn.tokon.tech/last.jpg"
		prompt    = "combine references"
	)
	model := Model{
		ID: "tokon-happywan-7-480p", Kind: "video", Adapter: tokonHappyWanAdapter,
		ProviderID: "fixture", UpstreamModel: tokonHappyWanModel, Resolutions: []string{"480p"},
		MinDuration: 4, MaxDuration: 45, PriceMicro: 300_000,
		BillingUnit: BillingUnitSecond, PriceVersion: "fixture",
		VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 45, MaxImages: 50, MaxAudioSeconds: 45, PriceMicro: 300_000, InputSecondPricing: true},
	}
	type reference struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	}
	var multimodal []reference
	images := make([]string, 50)
	for i := range images {
		images[i] = fmt.Sprintf("https://assets.example.test/image-%d.png", i)
		multimodal = append(multimodal, reference{"reference_image", images[i]})
	}
	videos := make([]string, 10)
	for i := range videos {
		videos[i] = fmt.Sprintf("https://assets.example.test/video-%d.mp4", i)
		multimodal = append(multimodal, reference{"reference_video", videos[i]})
	}
	audios := make([]string, 10)
	for i := range audios {
		audios[i] = fmt.Sprintf("https://assets.example.test/audio-%d.mp3", i)
		multimodal = append(multimodal, reference{"reference_audio", audios[i]})
	}
	for _, tc := range []struct {
		name, mode, aspectRatio, wireRatio string
		images, videos, audios             []string
		media                              []reference
		audio, returnLastFrame             bool
		prime                              bool
		operation                          string
	}{
		{name: "text", mode: "frames", aspectRatio: "auto", wireRatio: "adaptive"},
		{name: "frames", mode: "frames", aspectRatio: "auto", wireRatio: "adaptive", images: images[:2],
			media: []reference{{"first_frame", images[0]}, {"last_frame", images[1]}}, audio: true, returnLastFrame: true},
		{name: "70 references", mode: "multimodal", aspectRatio: "16:9", wireRatio: "16:9",
			images: images, videos: videos, audios: audios, media: multimodal, audio: true, prime: true},
		{name: "extend", mode: "multimodal", aspectRatio: "auto", wireRatio: "adaptive", operation: "extend",
			videos: videos[:1], media: []reference{{"reference_video", videos[0]}}, audio: true, prime: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := model
			if tc.prime {
				model.ID, model.UpstreamModel = "tokon-happywan-prime-7-480p", tokonHappyWanPrimeModel
			}
			if tc.operation != "" {
				model.ID = "tokon-happywan-prime-8-480p"
			}
			client := &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "Bearer fixture-key" {
					t.Fatalf("authorization = %q", req.Header.Get("Authorization"))
				}
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}
				switch req.Method + " " + req.URL.String() {
				case "POST " + submitURL:
					if req.Header.Get("X-DashScope-Async") != "enable" {
						t.Fatal("submission must explicitly enable asynchronous execution")
					}
					var body struct {
						Model string `json:"model"`
						Input struct {
							Prompt string      `json:"prompt"`
							Media  []reference `json:"media"`
						} `json:"input"`
						Parameters struct {
							Resolution        string  `json:"resolution"`
							Ratio             string  `json:"ratio"`
							Duration          int     `json:"duration"`
							ReferenceTaskType *string `json:"reference_task_type"`
							Audio             *bool   `json:"audio"`
							ReturnLastFrame   *bool   `json:"return_last_frame"`
						} `json:"parameters"`
					}
					decoder := json.NewDecoder(req.Body)
					decoder.DisallowUnknownFields()
					if err := decoder.Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body.Model != model.UpstreamModel || body.Input.Prompt != prompt || !reflect.DeepEqual(body.Input.Media, tc.media) {
						t.Fatalf("unexpected HappyWan input: model=%q prompt=%q media=%+v", body.Model, body.Input.Prompt, body.Input.Media)
					}
					p := body.Parameters
					if p.Resolution != "480P" || p.Ratio != tc.wireRatio || p.Duration != 45 {
						t.Fatalf("unexpected HappyWan parameters: %+v", p)
					}
					if tc.operation == "" && (p.ReferenceTaskType != nil || p.Audio != nil || p.ReturnLastFrame != nil) {
						t.Fatalf("seven-fold request contains optional parameters: %+v", p)
					}
					if tc.operation != "" && (p.ReferenceTaskType == nil || *p.ReferenceTaskType != tc.operation ||
						p.Audio == nil || !*p.Audio || p.ReturnLastFrame == nil || *p.ReturnLastFrame) {
						t.Fatalf("unexpected extend parameters: %+v", p)
					}
					response.Body = io.NopCloser(strings.NewReader(`{"output":{"task_id":"task-happywan","task_status":"PENDING"},"request_id":"submitted"}`))
				case "GET " + queryURL:
					if req.Header.Get("X-DashScope-Async") != "" {
						t.Fatal("async execution header must be scoped to submission")
					}
					response.Body = io.NopCloser(strings.NewReader(`{"output":{"task_id":"task-happywan","task_status":"SUCCEEDED","video_url":"` + videoURL + `","last_frame_url":"` + lastFrame + `"},"usage":{"input_video_duration":12.345,"output_video_duration":45}}`))
				default:
					return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
				}
				return response, nil
			})}
			provider := Provider{BaseURL: "https://tokon.tech/v1", Adapter: tokonHappyWanAdapter, Key: "fixture-key", Client: client}
			request := CanvasRequest{Kind: "video", ReferenceMode: tc.mode, Prompt: prompt, Resolution: "480p", AspectRatio: tc.aspectRatio,
				Duration: 45, GenerateAudio: &tc.audio, ReturnLastFrame: &tc.returnLastFrame, VideoOperation: tc.operation}
			var taskID string
			var err error
			if tc.mode == "multimodal" {
				taskID, err = provider.CanvasMultimodalVideo(t.Context(), model, request, tc.images, tc.videos, tc.audios)
			} else {
				taskID, err = provider.CanvasVideo(t.Context(), model, request, tc.images)
			}
			if err != nil || taskID != "task-happywan" {
				t.Fatalf("submit = %q, %v", taskID, err)
			}
			result, err := provider.Query(t.Context(), taskID)
			if err != nil || result.Status != "succeeded" || result.Content.VideoURL != videoURL || result.Content.LastFrameURL != lastFrame ||
				tokonHappyWanMilliseconds(result.InputVideoDuration) != 12_345 || tokonHappyWanMilliseconds(result.OutputVideoDuration) != 45_000 {
				t.Fatalf("query = %+v, %v", result, err)
			}
		})
	}
}

func TestTokonHappyWanQueryNormalizesDashScopeTaskStatus(t *testing.T) {
	for _, tc := range []struct {
		upstreamStatus string
		status         string
	}{
		{upstreamStatus: "PENDING", status: "queued"},
		{upstreamStatus: "RUNNING", status: "running"},
		{upstreamStatus: "CANCELED", status: "cancelled"},
		{upstreamStatus: "FAILED", status: "failed"},
	} {
		t.Run(tc.upstreamStatus, func(t *testing.T) {
			client := &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.String() != "https://tokon.tech/api/v1/tasks/task-happywan" {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL)
				}
				detail := ""
				if tc.upstreamStatus == "FAILED" {
					detail = `,"code":"InvalidParameter","message":"invalid reference media"`
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(
					`{"request_id":"fixture-query","output":{"task_id":"task-happywan","task_status":"` + tc.upstreamStatus + `"` + detail + `}}`,
				))}, nil
			})}
			provider := Provider{BaseURL: "https://tokon.tech/api/v3", Adapter: tokonHappyWanAdapter, Key: "fixture-key", Client: client}
			result, err := provider.Query(t.Context(), "task-happywan")
			if err != nil || result.Status != tc.status || result.Content.VideoURL != "" {
				t.Fatalf("query = %+v, %v", result, err)
			}
			if tc.upstreamStatus == "FAILED" && (result.Error.Code != "InvalidParameter" || result.Error.Diagnostic.Message != "invalid reference media" ||
				result.Error.Diagnostic.RequestID != "fixture-query") {
				t.Fatalf("query lost upstream error details: %+v", result.Error)
			}
		})
	}
}

func TestTokonHappyWanPollsExistingArkTaskWhenDashScopeCannotFindIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"unknown task status", http.StatusOK, `{"output":{"task_status":"UNKNOWN"}}`},
		{"not found", http.StatusNotFound, `{"code":"TaskNotFound","message":"task not found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				switch {
				case calls == 1 && req.Method == http.MethodGet && req.URL.String() == "https://tokon.tech/api/v1/tasks/legacy-task":
					return &http.Response{StatusCode: tc.code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				case calls == 2 && req.Method == http.MethodGet && req.URL.String() == "https://tokon.tech/api/v3/contents/generations/tasks/legacy-task":
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(
						`{"id":"legacy-task","status":"succeeded","usage":{"input_video_duration":2.375,"output_video_duration":7.25}}`,
					))}, nil
				default:
					return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
				}
			})}
			provider := Provider{BaseURL: "https://tokon.tech", Adapter: tokonHappyWanAdapter, Key: "fixture-key", Client: client}
			result, err := provider.Query(t.Context(), "legacy-task")
			if err != nil || calls != 2 || result.Status != "succeeded" ||
				result.Content.VideoURL != "https://tokon.tech/v1/videos/legacy-task/content" ||
				tokonHappyWanMilliseconds(result.InputVideoDuration) != 2_375 || tokonHappyWanMilliseconds(result.OutputVideoDuration) != 7_250 {
				t.Fatalf("legacy query calls=%d result=%+v error=%v", calls, result, err)
			}
		})
	}
}

func TestTokonHappyWanKeepsSubmissionRejectionDetails(t *testing.T) {
	const requestID = "fixture-rejected"
	model := Model{
		ID: "tokon-happywan-7-720p", Kind: "video", Adapter: tokonHappyWanAdapter,
		ProviderID: "fixture", UpstreamModel: tokonHappyWanModel, Resolutions: []string{"720p"},
		MinDuration: 4, MaxDuration: 45, PriceMicro: 30_000_000,
		BillingUnit: BillingUnitSecond, PriceVersion: "fixture",
	}
	request := CanvasRequest{Kind: "video", Prompt: "prompt", Resolution: "720p", AspectRatio: "16:9", Duration: 5}
	for _, tc := range []struct {
		name string
		body string
		code string
	}{
		{
			name: "nested Tokon error",
			body: `{"error":{"code":"","message":"invalid reference, key fixture-key","type":"invalid_request_error"},"request_id":"` + requestID + `"}`,
		},
		{
			name: "top-level DashScope error",
			body: `{"code":"InvalidParameter","message":"invalid reference, key fixture-key","request_id":"` + requestID + `"}`,
			code: "InvalidParameter",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodPost || req.URL.String() != "https://tokon.tech/api/v1/services/aigc/video-generation/video-synthesis" {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			provider := Provider{BaseURL: "https://tokon.tech/v1", Adapter: tokonHappyWanAdapter, Key: "fixture-key", Client: client}
			taskID, err := provider.CanvasVideo(t.Context(), model, request, nil)
			if err == nil || err.Error() != "provider_http_400" || calls != 1 || taskID != "" {
				t.Fatalf("submit calls=%d task=%q error=%v", calls, taskID, err)
			}
			diagnostic := providerDiagnosticFrom(err)
			if diagnostic.HTTPStatus != http.StatusBadRequest || diagnostic.RequestID != requestID || diagnostic.Code != tc.code ||
				diagnostic.Message != "invalid reference, key [redacted]" || strings.Contains(diagnostic.Response, "fixture-key") {
				t.Fatalf("unexpected provider diagnostic %+v", diagnostic)
			}
		})
	}
}

func TestHappyWanSecondsUsageSnapshotChargesInputAndOutputMilliseconds(t *testing.T) {
	model := Model{
		ID: "tokon-happywan-7-720p", Kind: "video", Adapter: tokonHappyWanAdapter, UpstreamModel: tokonHappyWanModel,
		BillingUnit: BillingUnitSecond, PriceMicro: 30_000_000, CostMicro: 21_000_000, PriceVersion: "fixture",
		VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 45, MaxImages: 50, MaxAudioSeconds: 45, PriceMicro: 30_000_000, CostMicro: 21_000_000, InputSecondPricing: true},
	}
	project := &Project{Canvas: &CanvasRequest{Kind: "video", ModelID: model.ID, VideoReferences: []CanvasVideoReference{{AssetID: "reference"}}}}
	shot := Shot{ProviderInputMilliseconds: 12_345, ProviderOutputMilliseconds: 45_000}
	usage := happyWanUsage(store.UsageRecord{}, project, shot, model)
	if usage.CreditsMicro != 1_720_350_000 || usage.PriceSnapshot == nil || usage.PriceSnapshot.Cost.EstimatedMicro == nil || *usage.PriceSnapshot.Cost.EstimatedMicro != 1_204_245_000 {
		t.Fatalf("unexpected fractional-seconds settlement: credits=%d snapshot=%+v", usage.CreditsMicro, usage.PriceSnapshot)
	}
	if usage.PriceSnapshot.Sale.InputMilliseconds != shot.ProviderInputMilliseconds || usage.PriceSnapshot.Sale.OutputMilliseconds != shot.ProviderOutputMilliseconds ||
		usage.PriceSnapshot.Sale.InputPerSecond != "0.30000000" {
		t.Fatalf("usage snapshot lost input/output timing: %+v", usage.PriceSnapshot.Sale)
	}
}
