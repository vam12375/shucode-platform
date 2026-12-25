package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonSeedance26WorkerBillsActualTokens(t *testing.T) {
	const base = "https://tokon.tech"
	const tasks = base + "/api/v3/contents/generations/tasks"
	const result = base + "/v1/videos/task-fixture/content"
	video, err := os.ReadFile("testdata/blue.mp4")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, upstream, resolution, usage string
		reference                         bool
		quote, tokens, charge, cost       int64
	}{
		{"standard", "doubao-seedance-2-6", "4k", `{"completion_tokens":12345,"total_tokens":67890}`, false, 583_200_000, 12345, 1_234_500, 864_150},
		{"flash reference", "doubao-seedance-2-6-flash", "1080p", `{"total_tokens":12345}`, true, 145_800_000, 12345, 617_250, 432_075},
		{"missing usage", "doubao-seedance-2-6-flash", "720p", `null`, false, 64_800_000, 0, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			provider, err := f.s.Repo.Store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
				Name: "Tokon Seedance9折Neptune", BaseURL: base + "/v1", Protocol: store.ProtocolOpenAIChatCompletions, APIKeyCiphertext: "fixture",
			})
			if err != nil {
				t.Fatal(err)
			}
			model := Model{
				ID: "v", Kind: "video", Name: "Tokon fixture", Adapter: "ark", ProviderID: provider.ID, UpstreamModel: test.upstream,
				MinDuration: 4, MaxDuration: 30, Resolutions: []string{test.resolution}, PriceVersion: "v1", BillingUnit: BillingUnitToken,
				TokenPriceMicroPerMillion: 100_000_000, TokenCostMicroPerMillion: 70_000_000,
				VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 30, MaxImages: 8, TokenPriceMicroPerMillion: 50_000_000, TokenCostMicroPerMillion: 35_000_000},
			}
			save := func() {
				t.Helper()
				raw, err := json.Marshal([]Model{model})
				if err != nil {
					t.Fatal(err)
				}
				if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
					t.Fatal(err)
				}
			}
			save()
			req := CanvasRequest{
				Kind: "video", ModelID: model.ID, ReferenceMode: "frames", Prompt: "slow pan", Count: 1,
				Resolution: test.resolution, AspectRatio: "16:9", Duration: 30, ExpectedQuoteMicro: test.quote,
				BoardID: "board", NodeID: "node", WorkspacePath: "/fixture",
			}
			if test.reference {
				req.ReferenceMode = "multimodal"
				req.VideoReferences = []CanvasVideoReference{{AssetID: canvasReferenceAsset(t, f, "video", 5).ID}}
			}
			var submits, polls, downloads int
			client := &http.Client{Transport: referenceTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing Tokon authorization")
				}
				resp := &http.Response{StatusCode: http.StatusOK}
				switch r.Method + " " + r.URL.String() {
				case "POST " + tasks:
					submits++
					var body struct {
						Model, Resolution string
						Duration          int
						Content           []struct{ Role string }
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != test.upstream || body.Duration != req.Duration || body.Resolution != test.resolution {
						t.Errorf("unexpected Tokon request: %+v, %v", body, err)
					}
					if test.reference && (len(body.Content) != 2 || body.Content[1].Role != "reference_video") {
						t.Errorf("missing reference video: %+v", body.Content)
					}
					resp.Body = io.NopCloser(strings.NewReader(`{"id":"task-fixture"}`))
				case "GET " + tasks + "/task-fixture":
					polls++
					resp.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"status":"succeeded","content":{"video_url":%q},"duration":30,"usage":%s}`, result, test.usage)))
				case "GET " + result:
					downloads++
					resp.Header = http.Header{"Content-Type": {"video/mp4"}}
					resp.Body = io.NopCloser(bytes.NewReader(video))
				default:
					return nil, fmt.Errorf("unexpected Tokon request %s %s", r.Method, r.URL.Path)
				}
				return resp, nil
			})}
			f.s.Blobs.Client = client
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{BaseURL: provider.BaseURL, Adapter: "ark", Key: "fixture", Client: client}, nil
			}
			p, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), req)
			if err != nil {
				t.Fatal(err)
			}
			f.s.Tick(ctx)
			reservation := current(t, f, p).Shots[0].ReservationID
			// 受理后修改目录，原任务的售价和成本仍取受理时的快照。
			model.PriceVersion = "v2"
			model.TokenPriceMicroPerMillion *= 2
			model.TokenCostMicroPerMillion *= 2
			model.VideoReference.TokenPriceMicroPerMillion *= 2
			model.VideoReference.TokenCostMicroPerMillion *= 2
			save()
			for range 6 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			if p.Status != "completed" || p.OutputAssetID == "" || p.ChargedMicro != test.charge || submits != 1 || polls != 1 || downloads != 1 {
				t.Fatalf("status=%s error=%s charged=%d submits=%d polls=%d downloads=%d", p.Status, p.Error, p.ChargedMicro, submits, polls, downloads)
			}
			rows, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
			if err != nil {
				t.Fatal(err)
			}
			if test.tokens == 0 {
				if len(rows) != 0 || !p.HasPendingVideoUsage() || reservation == "" || p.Shots[0].ReservationID != reservation {
					t.Fatal("missing usage must preserve the pending task without charging")
				}
				return
			}
			if len(rows) != 1 || rows[0].RequestID != "media:"+reservation || rows[0].OutputTokens != test.tokens || rows[0].CreditsMicro != test.charge {
				t.Fatalf("unexpected usage: %+v", rows)
			}
			snapshot := rows[0].PriceSnapshot
			if snapshot == nil || snapshot.Sale.Unit != "token" || snapshot.Sale.Quantity != test.tokens || snapshot.Cost.PricingVersion != "v1" ||
				snapshot.Cost.EstimatedMicro == nil || *snapshot.Cost.EstimatedMicro != test.cost {
				t.Fatalf("unexpected frozen pricing: %+v", snapshot)
			}
		})
	}
}
