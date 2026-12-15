package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonHappyWanWorkerArchivesAndSettlesInputAndOutputMilliseconds(t *testing.T) {
	for _, tc := range []struct {
		name          string
		usage         string
		missingInput  bool
		missingOutput bool
		retryRejected bool
		returnTail    bool
	}{
		{name: "complete_usage_after_retry", usage: `{"input_video_duration":2.375,"output_video_duration":7.25,"duration":9.625}`, retryRejected: true},
		{name: "complete_usage_with_tail", usage: `{"input_video_duration":2.375,"output_video_duration":7.25,"duration":9.625}`, returnTail: true},
		{name: "missing_input", usage: `{"output_video_duration":7.25,"duration":9.625}`, missingInput: true},
		{name: "missing_output", usage: `{"input_video_duration":2.375,"duration":9.625}`, missingOutput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			const base = "https://tokon.tech"
			const taskID = "task-happywan-worker"
			const submitURL = base + "/api/v1/services/aigc/video-generation/video-synthesis"
			const queryPath = base + "/api/v1/tasks/" + taskID
			const resultURL = "https://cdn.tokon.tech/happywan-worker.mp4?signature=fixture"
			const tailURL = "https://cdn.tokon.tech/happywan-worker.png?signature=fixture"
			group, key, modelID, minDuration := tokonHappyWanEightGroup, "happywan-eight-fixture", "tokon-happywan-8-720p", 2
			if tc.retryRejected {
				group, key, modelID, minDuration = tokonHappyWanSevenGroup, "happywan-seven-fixture", "tokon-happywan-7-720p", 4
			}
			const inputMilliseconds, outputMilliseconds = 2_375, 7_250
			provider, err := f.s.Repo.Store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
				Name: group, BaseURL: base, Protocol: store.ProtocolOpenAIChatCompletions,
				APIKeyCiphertext: "fixture-encrypted",
			})
			if err != nil {
				t.Fatal(err)
			}
			model := Model{
				ID: modelID, Name: group, Kind: "video", Adapter: tokonHappyWanAdapter,
				ProviderID: provider.ID, UpstreamModel: tokonHappyWanModel, Resolutions: []string{"720p"},
				MinDuration: minDuration, MaxDuration: 45, PriceMicro: 300_000, CostMicro: 240_000, GenerateAudio: tc.returnTail,
				PriceVersion: "fixture", BillingUnit: BillingUnitSecond,
				VideoReference: &VideoReferenceCapability{
					MaxDurationSeconds: 45, MaxImages: 50, MaxAudioSeconds: 45, InputSecondPricing: true,
					PriceMicro: 150_000, CostMicro: 120_000,
				},
			}
			if err := ValidateModels([]Model{model}); err != nil {
				t.Fatal(err)
			}
			catalog, err := json.Marshal([]Model{model})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, catalog); err != nil {
				t.Fatal(err)
			}
			video, err := os.ReadFile("testdata/blue.mp4")
			if err != nil {
				t.Fatal(err)
			}
			asset := Asset{
				ID: uuid.NewString(), Name: "reference.mp4", Kind: "video", Mime: "video/mp4",
				DurationSeconds: 2.375, Size: int64(len(video)), Width: 1280, Height: 720,
			}
			assetPath := f.s.Blobs.Path(f.team, asset.ID)
			if err := os.MkdirAll(filepath.Dir(assetPath), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(assetPath, video, 0600); err != nil {
				t.Fatal(err)
			}
			if err := f.s.Repo.AddAsset(ctx, f.team, asset); err != nil {
				t.Fatal(err)
			}
			f.s.ReferenceProbe = func(_ context.Context, path string) (ReferenceMetadata, error) {
				data, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(data, video) {
					t.Fatalf("probe did not receive the archived result: %v", err)
				}
				return ReferenceMetadata{DurationSeconds: 7.25, Width: 1280, Height: 720}, nil
			}
			var submits, polls, downloads, tailDownloads int
			var rejectedReservationID string
			client := &http.Client{Transport: referenceTransport(func(r *http.Request) (*http.Response, error) {
				wantAuthorization := "Bearer " + key
				if r.URL.String() == resultURL || r.URL.String() == tailURL {
					wantAuthorization = ""
				}
				if got := r.Header.Get("Authorization"); got != wantAuthorization {
					t.Fatalf("unexpected HappyWan authorization %q", got)
				}
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}
				switch r.Method + " " + r.URL.String() {
				case "POST " + submitURL:
					submits++
					if r.Header.Get("X-DashScope-Async") != "enable" {
						t.Fatal("submission must explicitly enable asynchronous execution")
					}
					var body struct {
						Model string `json:"model"`
						Input struct {
							Prompt string `json:"prompt"`
							Media  []struct {
								Type string `json:"type"`
								URL  string `json:"url"`
							} `json:"media"`
						} `json:"input"`
						Parameters struct {
							Duration        int    `json:"duration"`
							Resolution      string `json:"resolution"`
							Ratio           string `json:"ratio"`
							Audio           *bool  `json:"audio"`
							ReturnLastFrame *bool  `json:"return_last_frame"`
						} `json:"parameters"`
					}
					decoder := json.NewDecoder(r.Body)
					decoder.DisallowUnknownFields()
					if err := decoder.Decode(&body); err != nil || body.Model != "happywan" || body.Parameters.Duration != 8 ||
						body.Parameters.Resolution != "720P" || body.Parameters.Ratio != "16:9" || body.Input.Prompt != "match the reference movement" || len(body.Input.Media) != 1 ||
						body.Input.Media[0].Type != "reference_video" || !strings.Contains(body.Input.Media[0].URL, "/"+asset.ID+"?") {
						t.Fatalf("unexpected HappyWan submission: %+v, %v", body, err)
					}
					if tc.retryRejected && (body.Parameters.Audio != nil || body.Parameters.ReturnLastFrame != nil) {
						t.Fatalf("seven-fold channel received unsupported options: %+v", body.Parameters)
					}
					if tc.returnTail && (body.Parameters.Audio == nil || *body.Parameters.Audio || body.Parameters.ReturnLastFrame == nil || !*body.Parameters.ReturnLastFrame) {
						t.Fatalf("eight-fold channel lost explicitly requested options: %+v", body.Parameters)
					}
					if tc.retryRejected && submits == 1 {
						pending, err := f.s.Repo.Store.ListOpenReservations(ctx, 10)
						if err != nil || len(pending) != 1 {
							t.Fatalf("expected a single request identity before rejection: %v, %v", pending, err)
						}
						rejectedReservationID = pending[0].ID
						response.StatusCode = http.StatusBadRequest
						response.Body = io.NopCloser(strings.NewReader(`{"code":"BAD_REQUEST","message":"当前渠道不支持这些参数：audio, reference_task_type, return_last_frame, watermark","request_id":"rejected-request"}`))
						return response, nil
					}
					response.Body = io.NopCloser(strings.NewReader(`{"output":{"task_id":"` + taskID + `","task_status":"PENDING"}}`))
				case "GET " + queryPath:
					polls++
					tail := ""
					if tc.returnTail {
						tail = `,"last_frame_url":"` + tailURL + `"`
					}
					response.Body = io.NopCloser(strings.NewReader(`{"output":{"task_id":"` + taskID + `","task_status":"SUCCEEDED","video_url":"` + resultURL + `"` + tail + `},"usage":` + tc.usage + `}`))
				case "GET " + resultURL:
					downloads++
					response.Header.Set("Content-Type", "video/mp4")
					response.Body = io.NopCloser(bytes.NewReader(video))
				case "GET " + tailURL:
					tailDownloads++
					var tail bytes.Buffer
					if err := png.Encode(&tail, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
						t.Fatal(err)
					}
					response.Header.Set("Content-Type", "image/png")
					response.Body = io.NopCloser(&tail)
				default:
					return nil, fmt.Errorf("unexpected upstream request %s %s", r.Method, r.URL)
				}
				return response, nil
			})}
			f.s.Blobs.Client = client
			f.s.Provider = func(_ context.Context, frozen Model) (Provider, error) {
				if frozen.ProviderID != provider.ID {
					return Provider{}, fmt.Errorf("unexpected frozen channel %s", frozen.ProviderID)
				}
				return Provider{BaseURL: base, Adapter: tokonHappyWanAdapter, Key: key, Client: client}, nil
			}
			request := CanvasRequest{
				Kind: "video", ModelID: model.ID, ReferenceMode: "multimodal", Prompt: "match the reference movement",
				VideoReferences: []CanvasVideoReference{{AssetID: asset.ID}}, Resolution: "720p", AspectRatio: "16:9",
				Duration: 8, Count: 1, ExpectedQuoteMicro: 8*300_000 + 45*150_000,
				BoardID: "board", NodeID: "node", WorkspacePath: "/fixture",
			}
			if tc.returnTail {
				audio, tail := false, true
				request.GenerateAudio, request.ReturnLastFrame = &audio, &tail
			}
			project, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), request)
			if err != nil {
				t.Fatal(err)
			}
			wantSubmits := 1
			if tc.retryRejected {
				for range 3 {
					f.s.Tick(ctx)
				}
				project = current(t, f, project)
				shot := project.Shots[0]
				if project.Status != "failed" || shot.Error != "provider_rejected" || shot.VideoTaskID != "" || shot.ReservationID != "" || project.ChargedMicro != 0 || submits != 1 || polls != 0 || downloads != 0 {
					t.Fatalf("rejected request did not close cleanly: status=%s, shot=%+v, submits=%d polls=%d downloads=%d", project.Status, shot, submits, polls, downloads)
				}
				rejected, err := f.s.Repo.Store.GetQuotaReservation(ctx, rejectedReservationID)
				if err != nil || rejected == nil || rejected.Status != store.ReservationReleased {
					t.Fatalf("request identity was not released: %v, %v", rejected, err)
				}
				diagnostics := project.ProviderDiagnostics
				if len(diagnostics) != 1 || diagnostics[0].Code != "BAD_REQUEST" || diagnostics[0].RequestID != "rejected-request" {
					t.Fatalf("rejection diagnostics were lost: %+v", diagnostics)
				}
				// 旧七折任务的失败快照可能曾保存两个开关，重试仍须采用受支持的渠道参数。
				project, err = f.s.Mutate(ctx, f.team, project.ID, project.Version, func(p *Project) error {
					audio, tail := true, true
					p.Canvas.GenerateAudio, p.Canvas.ReturnLastFrame = &audio, &tail
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				project, err = f.s.Action(ctx, f.team, project.ID, project.Version, "retry")
				if err != nil || project.Status != "queued" || project.Shots[0].Attempt != shot.Attempt+1 {
					t.Fatalf("retry did not queue the failed shot for its next attempt: %v, %v", project, err)
				}
				wantSubmits++
			}
			f.s.Tick(ctx)
			project = current(t, f, project)
			reservationID := project.Shots[0].ReservationID
			if reservationID == "" || reservationID == rejectedReservationID || project.Shots[0].VideoTaskID != taskID || submits != wantSubmits || polls != 0 {
				t.Fatalf("generation did not persist the accepted task and request identity: submits=%d polls=%d", submits, polls)
			}
			for range 5 {
				f.s.Tick(ctx)
			}
			project = current(t, f, project)
			shot := project.Shots[0]
			if shot.OutputAssetID == "" || shot.VideoTaskID != taskID || submits != wantSubmits || polls != 1 || downloads != 1 {
				t.Fatalf("generation did not archive exactly one video: %+v, submits=%d polls=%d downloads=%d", shot, submits, polls, downloads)
			}
			if tc.missingInput || tc.missingOutput {
				if project.Status != "reconciliation_required" || shot.Error != "provider_usage_missing" || project.ChargedMicro != 0 {
					t.Fatalf("missing usage must preserve the asset without settlement: status=%s, error=%s, charged=%d", project.Status, shot.Error, project.ChargedMicro)
				}
				rows, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
				if err != nil || len(rows) != 0 {
					t.Fatalf("incomplete provider usage affected the ledger: rows=%d, err=%v", len(rows), err)
				}
				input := int64(inputMilliseconds)
				review := Reconciliation{Version: project.Version, Outcome: "video_usage", Reason: "verified provider duration", InputMilliseconds: &input, OutputMilliseconds: outputMilliseconds}
				changedEvidence := review
				if tc.missingInput {
					changedEvidence.OutputMilliseconds++
				} else {
					changedInput := input + 1
					changedEvidence.InputMilliseconds = &changedInput
				}
				if _, err := f.s.Reconcile(ctx, f.team, project.ID, changedEvidence); !errors.Is(err, ErrConflict) {
					t.Fatalf("changing verified duration returned %v", err)
				}
				if _, err := f.s.Reconcile(ctx, f.team, project.ID, review); err != nil {
					t.Fatal(err)
				}
			}
			for range 5 {
				f.s.Tick(ctx)
			}
			project = current(t, f, project)
			const wantSale = 2_531_250
			const wantCost = 2_025_000
			if project.Status != "completed" || project.OutputAssetID != shot.OutputAssetID || project.ChargedMicro != wantSale || submits != wantSubmits || polls != 1 || downloads != 1 {
				t.Fatalf("unexpected completion: status=%s charged=%d, submits=%d polls=%d downloads=%d", project.Status, project.ChargedMicro, submits, polls, downloads)
			}
			if tc.retryRejected && (project.Canvas.GenerateAudio == nil || !*project.Canvas.GenerateAudio || project.Canvas.ReturnLastFrame == nil || !*project.Canvas.ReturnLastFrame || project.Shots[0].LastFrameAssetID != "") {
				t.Fatalf("retry changed the frozen settings or fabricated a tail frame: canvas=%+v, models=%+v, shot=%+v", project.Canvas, project.Models, project.Shots[0])
			}
			if tc.returnTail && (project.Shots[0].LastFrameAssetID == "" || tailDownloads != 1) {
				t.Fatalf("eight-fold channel did not archive its tail frame once: asset=%q downloads=%d", project.Shots[0].LastFrameAssetID, tailDownloads)
			}
			rows, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
			if err != nil || len(rows) != 1 {
				t.Fatalf("want one settlement, got %d, %v", len(rows), err)
			}
			row := rows[0]
			snapshot := row.PriceSnapshot
			if row.RequestID != "media:"+reservationID || row.CreditsMicro != wantSale || snapshot == nil ||
				snapshot.Sale.InputMilliseconds != inputMilliseconds || snapshot.Sale.OutputMilliseconds != outputMilliseconds ||
				snapshot.Cost.EstimatedMicro == nil || *snapshot.Cost.EstimatedMicro != wantCost {
				t.Fatalf("wrong HappyWan billing: %+v, pricing=%+v", row, snapshot)
			}
		})
	}
}
