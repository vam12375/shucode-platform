package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonFlashWorkerSettlesVerifiedSeconds(t *testing.T) {
	for _, test := range []struct {
		name, durationField string
		measured            float64
		seconds             int64
		manual              bool
		legacy              bool
	}{
		{name: "provider duration", durationField: `,"duration":4`, measured: 7, seconds: 4},
		{name: "missing duration", measured: 6.98, seconds: 7},
		{name: "out of range duration", durationField: `,"duration":31`, measured: 7, seconds: 7},
		{name: "fractional duration", durationField: `,"duration":5.5`, measured: 7, seconds: 7},
		{name: "unreadable duration", durationField: `,"duration":"unavailable"`, measured: 7, seconds: 7},
		{name: "legacy reconciliation", measured: 30.08, seconds: 30, legacy: true},
		{name: "no valid evidence", measured: 31, seconds: 7, manual: true},
		{name: "ambiguous measured duration", measured: 6.80, seconds: 7, manual: true},
		{name: "probe failure", seconds: 7, manual: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			const base = "https://tokon.tech"
			provider, err := f.s.Repo.Store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
				Name: "Tokon Neptune fixture", BaseURL: base + "/v1", Protocol: store.ProtocolOpenAIChatCompletions,
				APIKeyCiphertext: "fixture-encrypted",
			})
			if err != nil {
				t.Fatal(err)
			}
			video, err := os.ReadFile("testdata/blue.mp4")
			if err != nil {
				t.Fatal(err)
			}
			f.s.ReferenceProbe = func(_ context.Context, localPath string) (ReferenceMetadata, error) {
				data, readErr := os.ReadFile(localPath)
				if readErr != nil || !bytes.Equal(data, video) {
					t.Fatalf("probe did not receive the archived result: %v", readErr)
				}
				if test.measured == 0 {
					return ReferenceMetadata{}, errors.New("fixture probe failed")
				}
				return ReferenceMetadata{DurationSeconds: test.measured, Width: 1280, Height: 720}, nil
			}
			model := Model{
				ID: "tokon-seedance-2.5-flash-720p", Name: "Tokon Seedance 2.5 Flash", Kind: "video",
				ProviderID: provider.ID, UpstreamModel: "seedance-2.5-flash", Adapter: "ark",
				Resolutions: []string{"720p"}, MinDuration: 4, MaxDuration: 30, BillingUnit: BillingUnitSecond,
				PriceMicro: 128_000_000, CostMicro: 89_424_000, PriceVersion: "v1",
			}
			raw, err := json.Marshal([]Model{model})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
				t.Fatal(err)
			}

			const taskID = "task-flash-fixture"
			const outputURL = base + "/v1/videos/" + taskID + "/content"
			const requestedSeconds = 30
			tailURL := f.server.URL + "/result.png"
			var submits, polls, downloads int
			client := &http.Client{Transport: referenceTransport(func(r *http.Request) (*http.Response, error) {
				if got := r.Header.Get("Authorization"); got != "Bearer fixture-neptune" {
					t.Errorf("unexpected upstream authorization %q", got)
				}
				response := &http.Response{StatusCode: http.StatusOK}
				switch r.Method + " " + r.URL.String() {
				case "POST " + base + "/api/v3/contents/generations/tasks":
					submits++
					var body struct {
						Model           string `json:"model"`
						Duration        int    `json:"duration"`
						ReturnLastFrame bool   `json:"return_last_frame"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != model.UpstreamModel || body.Duration != requestedSeconds || !body.ReturnLastFrame {
						t.Errorf("unexpected upstream submit %+v, %v", body, err)
					}
					response.Body = io.NopCloser(bytes.NewBufferString(`{"id":"` + taskID + `"}`))
				case "GET " + base + "/api/v3/contents/generations/tasks/" + taskID:
					polls++
					body := fmt.Sprintf(`{"status":"succeeded","content":{"video_url":%q,"last_frame_url":%q},"usage":{"completion_tokens":12345}%s}`, outputURL, tailURL, test.durationField)
					response.Body = io.NopCloser(bytes.NewBufferString(body))
				case "GET " + outputURL:
					downloads++
					response.Header = http.Header{"Content-Type": {"video/mp4"}}
					response.Body = io.NopCloser(bytes.NewReader(video))
				default:
					return nil, fmt.Errorf("unexpected upstream request %s %s", r.Method, r.URL)
				}
				return response, nil
			})}
			f.s.Provider = func(_ context.Context, frozen Model) (Provider, error) {
				if frozen.ProviderID != model.ProviderID {
					return Provider{}, fmt.Errorf("unexpected frozen provider %s", frozen.ProviderID)
				}
				return Provider{BaseURL: base + "/v1", Adapter: "ark", Key: "fixture-neptune", Client: client}, nil
			}

			lastFrame := true
			req := CanvasRequest{
				Kind: "video", ModelID: model.ID, ReferenceMode: "frames", Prompt: "slow pan",
				Resolution: "720p", AspectRatio: "16:9", Duration: requestedSeconds, Count: 1, ReturnLastFrame: &lastFrame,
				ExpectedQuoteMicro: requestedSeconds * model.PriceMicro, BoardID: "board", NodeID: "node", WorkspacePath: "/fixture",
			}
			project, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), req)
			if err != nil {
				t.Fatal(err)
			}
			f.s.Tick(ctx)
			project = current(t, f, project)
			reservationID := project.Shots[0].ReservationID
			if reservationID == "" || project.Shots[0].VideoTaskID != taskID || submits != 1 || polls != 0 {
				t.Fatalf("original task was not recorded: %+v", project.Shots[0])
			}
			wantPolls := 1
			if test.legacy {
				wantPolls = 0
				project, err = f.s.Mutate(ctx, f.team, project.ID, project.Version, func(p *Project) error {
					p.Status, p.Error = "reconciliation_required", "provider_usage_missing"
					shot := &p.Shots[0]
					shot.Status, shot.Error = p.Status, p.Error
					shot.ResultURL, shot.LastFrameResultURL = outputURL, tailURL
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			for range 7 {
				f.s.Tick(ctx)
			}
			project = current(t, f, project)
			archivedAssetID := project.Shots[0].OutputAssetID
			if archivedAssetID == "" || submits != 1 || polls != wantPolls || downloads != 1 || f.imageDownloads.Load() != 2 {
				t.Fatalf("original result was not archived once with a tail retry: %s, submits=%d polls=%d downloads=%d tail attempts=%d",
					project.Status, submits, polls, downloads, f.imageDownloads.Load())
			}
			if test.manual {
				shot := project.Shots[0]
				if project.Status != "reconciliation_required" || shot.Error != "provider_usage_missing" ||
					shot.ReservationID != reservationID || shot.VideoTaskID != taskID || shot.ResultURL != outputURL || shot.LastFrameResultURL != tailURL ||
					project.ChargedMicro != 0 {
					t.Fatalf("invalid duration did not keep the original task in reconciliation: %s %+v", project.Status, shot)
				}
				usage, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
				if err != nil || len(usage) != 0 {
					t.Fatalf("invalid duration charged usage: %+v, %v", usage, err)
				}
				reconciliation := Reconciliation{Version: project.Version, Outcome: "video_usage", Reason: "verified output duration"}
				invalid := reconciliation
				invalid.Tokens, invalid.OutputSeconds = 12345, test.seconds
				if _, err := f.s.Reconcile(ctx, f.team, project.ID, invalid); !errors.Is(err, ErrInvalid) {
					t.Fatalf("accepted token usage on a verified-second model: %v", err)
				}
				invalid.Tokens, invalid.OutputSeconds = 0, 31
				if _, err := f.s.Reconcile(ctx, f.team, project.ID, invalid); !errors.Is(err, ErrInvalid) {
					t.Fatalf("accepted invalid output duration: %v", err)
				}
				reconciliation.OutputSeconds = test.seconds
				project, err = f.s.Reconcile(ctx, f.team, project.ID, reconciliation)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.s.Reconcile(ctx, f.team, project.ID, reconciliation); !errors.Is(err, ErrConflict) {
					t.Fatalf("repeated evidence did not conflict with the new version: %v", err)
				}
				for range 7 {
					f.s.Tick(ctx)
				}
				project = current(t, f, project)
			}
			charge := test.seconds * model.PriceMicro
			if project.Status != "completed" || project.OutputAssetID != archivedAssetID || project.Shots[0].LastFrameAssetID == "" ||
				project.ChargedMicro != charge || submits != 1 || polls != wantPolls || downloads != 1 || f.imageDownloads.Load() != 2 {
				t.Fatalf("unexpected settled task: status=%s charge=%d submits=%d polls=%d downloads=%d", project.Status, project.ChargedMicro, submits, polls, downloads)
			}
			usage, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
			if err != nil || len(usage) != 1 || usage[0].RequestID != "media:"+reservationID || usage[0].CreditsMicro != charge || usage[0].PriceSnapshot == nil ||
				usage[0].PriceSnapshot.Sale.Quantity != test.seconds || usage[0].PriceSnapshot.Cost.EstimatedMicro == nil ||
				*usage[0].PriceSnapshot.Cost.EstimatedMicro != test.seconds*model.CostMicro {
				t.Fatalf("wrong verified-second usage: %+v, %v", usage, err)
			}
		})
	}
}
