package media

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonHappyWanSubmitAndPollUsesTokonArkVideoAPI(t *testing.T) {
	model := Model{
		ID: "tokon-happywan-7-480p", Kind: "video", Adapter: tokonHappyWanAdapter,
		ProviderID: "fixture", UpstreamModel: tokonHappyWanModel, Resolutions: []string{"480p"},
		MinDuration: 2, MaxDuration: 45, GenerateAudio: true, PriceMicro: 300_000,
		BillingUnit: BillingUnitSecond, PriceVersion: "fixture",
		VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 45, MaxImages: 50, MaxAudioSeconds: 45, PriceMicro: 300_000, InputSecondPricing: true},
	}
	client := &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Fatalf("authorization = %q", req.Header.Get("Authorization"))
		}
		response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}
		switch req.Method + " " + req.URL.String() {
		case "POST https://tokon.tech/api/v3/contents/generations/tasks":
			var body map[string]any
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			content, ok := body["content"].([]any)
			if !ok || len(content) != 71 || body["model"] != tokonHappyWanModel || body["duration"] != float64(45) || body["generate_audio"] != true {
				t.Fatalf("unexpected HappyWan submit body: model=%v duration=%v refs=%d", body["model"], body["duration"], len(content)-1)
			}
			response.Body = io.NopCloser(strings.NewReader(`{"id":"task-happywan"}`))
		case "GET https://tokon.tech/api/v3/contents/generations/tasks/task-happywan":
			response.Body = io.NopCloser(strings.NewReader(`{"status":"succeeded","usage":{"input_video_duration":12.345,"output_video_duration":45},"content":{"last_frame_url":"https://cdn.tokon.tech/last.jpg"}}`))
		default:
			return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
		}
		return response, nil
	})}
	provider := Provider{BaseURL: "https://tokon.tech/v1", Adapter: tokonHappyWanAdapter, Key: "fixture-key", Client: client}
	images := make([]string, 50)
	for i := range images {
		images[i] = fmt.Sprintf("https://assets.example.test/image-%d.png", i)
	}
	videos := make([]string, 10)
	for i := range videos {
		videos[i] = fmt.Sprintf("https://assets.example.test/video-%d.mp4", i)
	}
	audios := make([]string, 10)
	for i := range audios {
		audios[i] = fmt.Sprintf("https://assets.example.test/audio-%d.mp3", i)
	}
	request := CanvasRequest{Kind: "video", ReferenceMode: "multimodal", Prompt: "combine references", Resolution: "480p", AspectRatio: "16:9", Duration: 45}
	taskID, err := provider.CanvasMultimodalVideo(context.Background(), model, request, images, videos, audios)
	if err != nil || taskID != "task-happywan" {
		t.Fatalf("submit = %q, %v", taskID, err)
	}
	result, err := provider.Query(context.Background(), taskID)
	if err != nil || result.Status != "succeeded" || result.Content.VideoURL != "https://tokon.tech/v1/videos/task-happywan/content" ||
		tokonHappyWanMilliseconds(result.InputVideoDuration) != 12_345 || tokonHappyWanMilliseconds(result.OutputVideoDuration) != 45_000 {
		t.Fatalf("query = %+v, %v", result, err)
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
