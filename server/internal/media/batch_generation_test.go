package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func batchParameters() BatchParameters {
	return BatchParameters{OperationID: uuid.NewString(), Kind: "image", ModelID: "i", Resolution: "2K", AspectRatio: "16:9", PromptSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("original"))), ReferenceSHA256: []string{}}
}

func createBatch(t *testing.T, f *fixture, r BatchParameters, ids []string) *Project {
	t.Helper()
	ctx := context.Background()
	q, err := f.s.QuoteBatch(ctx, f.team, r)
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.s.CreateBatch(ctx, f.team, f.user, "device", q, "original", ids)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.s.CreateBatch(ctx, f.team, f.user, "device", q, "original", ids)
	if err != nil || again.ID != p.ID || again.Version != p.Version {
		t.Fatalf("duplicate %#v: %v", again, err)
	}
	if _, err = f.s.CreateBatch(ctx, f.team, f.user, "device", q, "changed", ids); err == nil {
		t.Fatal("accepted prompt change")
	}
	if other, err := f.s.GetBatch(ctx, f.team, "other", r.OperationID); err != nil || other != nil {
		t.Fatal("other user can read")
	}
	return p
}

func TestBatchImageRunsOnceAndDoesNotPublish(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	canvasRequest(t, f)
	f.s.ArchiveCanvasOutput = func(context.Context, CanvasArchiveInput) CanvasTeamAssetArchive {
		t.Fatal("unexpected automatic archive")
		return CanvasTeamAssetArchive{}
	}
	r := batchParameters()
	p := createBatch(t, f, r, nil)
	for range 12 {
		f.s.Tick(ctx)
	}
	p = current(t, f, p)
	if p.Status != "completed" || p.ChargedMicro != 10000000 || f.submits.Load() != 1 || p.Canvas != nil || p.Agent.Entry != "batch" {
		t.Fatalf("%+v", p)
	}
	if other, err := f.s.Create(ctx, f.team, f.user, "device", p.ID, Brief{}); other != nil || err == nil {
		t.Fatal("legacy project create exposed a batch project")
	}
	if other, err := f.s.CreateCanvas(ctx, f.team, f.user, "device", p.ID, CanvasRequest{}); other != nil || err == nil {
		t.Fatal("canvas reused a batch project")
	}
	if _, _, err := f.s.ValidateAgentGeneration(ctx, f.team, *p.Agent); err == nil {
		t.Fatal("agent accepted batch as an entry")
	}
	if other, _ := f.s.GetAgentGeneration(ctx, f.team, f.user, r.OperationID); other != nil {
		t.Fatal("legacy media API exposed batch")
	}
}

func TestBatchMultimodalVideoIsBoundToOrderedDigestsAndModelCapabilities(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	models, _ := f.s.Repo.Models(ctx)
	models[0].UpstreamModel = "doubao-seedance-2-0-260128"
	raw, _ := json.Marshal(models)
	if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	r := batchParameters()
	r.Kind = "video"
	r.ModelID = "v"
	r.Resolution = "720p"
	r.Duration = 8
	ids := []string{}
	for i := range 9 {
		data := append([]byte("\x89PNG\r\n\x1a\n"), byte(i))
		id, n, err := f.s.Blobs.Put(f.team, bytes.NewReader(data), 1024)
		if err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		if err = f.s.Repo.AddAsset(ctx, f.team, Asset{ID: id, Kind: "image", Mime: "image/png", Size: n, Checksum: digest}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		r.ReferenceSHA256 = append(r.ReferenceSHA256, digest)
	}
	bad := r
	bad.ReferenceSHA256 = append(append([]string{}, bad.ReferenceSHA256...), strings.Repeat("1", 64))
	if _, err := f.s.QuoteBatch(ctx, f.team, bad); err == nil {
		t.Fatal("accepted too many images")
	}
	q, err := f.s.QuoteBatch(ctx, f.team, r)
	if err != nil {
		t.Fatal(err)
	}
	ids[0], ids[1] = ids[1], ids[0]
	if _, err = f.s.CreateBatch(ctx, f.team, f.user, "device", q, "original", ids); err == nil {
		t.Fatal("swapped assets")
	}
	ids[0], ids[1] = ids[1], ids[0]
	p := createBatch(t, f, r, ids)
	f.s.Tick(ctx)
	f.requestMu.Lock()
	defer f.requestMu.Unlock()
	if len(f.requestBodies) != 1 {
		t.Fatalf("no submission: %+v", current(t, f, p))
	}
	content := f.requestBodies[0]["content"].([]any)
	if len(content) != 10 {
		t.Fatalf("lost references %v", content)
	}
	for i, id := range ids {
		entry := content[i+1].(map[string]any)
		if entry["role"] != "reference_image" || !strings.Contains(entry["image_url"].(map[string]any)["url"].(string), id) {
			t.Fatal("wrong order")
		}
	}
	models[0].BillingUnit = BillingUnitToken
	models[0].TokenPriceMicroPerMillion = 1000000
	raw, _ = json.Marshal(models)
	if err = f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.QuoteBatch(ctx, f.team, r); err == nil {
		t.Fatal("unbounded quote")
	}
}

func TestBatchAudioSynchronousResultUsesOnlyOriginalUsage(t *testing.T) {
	for _, ms := range []int{0, 1234} {
		t.Run(fmt.Sprint(ms), func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			config := BatchAudioConfig{ID: "batch-audio", Name: "Sound", UpstreamModel: "doubao-seed-audio-1-5-261128", ProviderID: uuid.NewString(), PriceMicroPerSecond: 100001, CostMicroPerSecond: 20000, PriceVersion: "v1"}
			data, _ := json.Marshal(config)
			if err := f.s.Repo.Store.SetConfigValue(ctx, BatchAudioKey, data); err != nil {
				t.Fatal(err)
			}
			var submits, downloads atomic.Int32
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == "POST" {
					submits.Add(1)
					var body struct {
						Model   string                        `json:"model"`
						Content []struct{ Type, Text string } `json:"content"`
					}
					if json.NewDecoder(req.Body).Decode(&body) != nil || req.URL.Path != "/contents/generations" || body.Model != config.UpstreamModel || len(body.Content) != 1 || body.Content[0].Type != "text" || body.Content[0].Text != "original" {
						t.Error("bad audio input")
					}
					fmt.Fprintf(w, `{"id":"sync","output_format":"wav","content":{"audios":[{"url":"%s/result"}]},"usage":{"duration_ms":%d,"final_duration_ms":2000}}`, server.URL, ms)
					return
				}
				if downloads.Add(1) == 1 {
					w.WriteHeader(503)
					return
				}
				w.Write([]byte("RIFF0000WAVEabcdefgh"))
			}))
			defer server.Close()
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{BaseURL: server.URL, Adapter: "ark", Client: server.Client()}, nil
			}
			f.s.ReferenceProbe = func(context.Context, string) (ReferenceMetadata, error) {
				return ReferenceMetadata{DurationSeconds: 2}, nil
			}
			r := batchParameters()
			r.Kind = "audio"
			r.ModelID = config.ID
			r.Resolution = "wav"
			r.AspectRatio = ""
			r.Duration = 30
			p := createBatch(t, f, r, nil)
			changed := config
			changed.PriceMicroPerSecond *= 2
			changed.PriceVersion = "v2"
			next, _ := json.Marshal(changed)
			if err := f.s.Repo.Store.SetConfigValue(ctx, BatchAudioKey, next); err != nil {
				t.Fatal(err)
			}
			for range 10 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			if submits.Load() != 1 || p.QuoteMicro != 360*config.PriceMicroPerSecond {
				t.Fatalf("repeated submit or wrong authorization %+v", p)
			}
			if ms == 0 {
				if p.Status != "reconciliation_required" || p.ChargedMicro != 0 {
					t.Fatal("missing usage must not estimate")
				}
				check := Reconciliation{Version: p.Version, Shot: 0, Outcome: "not_accepted", Reason: "verified provider response"}
				if _, err := f.s.Reconcile(ctx, f.team, p.ID, check); err == nil {
					t.Fatal("zero charge override after acceptance")
				}
				check.Outcome = "audio_result"
				check.AudioDurationMS = 360001
				if _, err := f.s.Reconcile(ctx, f.team, p.ID, check); err == nil {
					t.Fatal("accepted invalid usage")
				}
				check.AudioDurationMS = 1234
				if _, err := f.s.Reconcile(ctx, f.team, p.ID, check); err != nil {
					t.Fatal(err)
				}
				for range 10 {
					f.s.Tick(ctx)
				}
				p = current(t, f, p)
			}
			if submits.Load() != 1 || p.Status != "completed" || p.OutputAssetID == "" || p.ChargedMicro != 123402 || downloads.Load() != 2 {
				t.Fatalf("wrong settlement %+v", p)
			}
		})
	}
}

func TestBatchQuoteCoversHighestPricedOutputAndExcludesDisabledProviders(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	m := seedream55FixtureModel()
	m.ImagePricing.OutputTiers[0].PriceMicro = 40_000_000
	raw, _ := json.Marshal([]Model{m})
	if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	r := batchParameters()
	r.ModelID = m.ID
	r.ReferenceSHA256 = []string{strings.Repeat("1", 64)}
	q, err := f.s.QuoteBatch(ctx, f.team, r)
	if err != nil || q.QuoteMicro != 47_142_900 {
		t.Fatalf("unsafe upper bound %d: %v", q.QuoteMicro, err)
	}
	f.s.Provider = func(context.Context, Model) (Provider, error) { return Provider{}, ErrInvalid }
	if _, err := f.s.QuoteBatch(ctx, f.team, r); err != ErrBatchModel {
		t.Fatalf("disabled provider %v", err)
	}
}

func TestBatchUnknownSubmissionIsNotRetried(t *testing.T) {
	f := setup(t)
	canvasRequest(t, f)
	f.unknown = true
	p := createBatch(t, f, batchParameters(), nil)
	ctx := context.Background()
	for range 10 {
		f.s.Tick(ctx)
	}
	p = current(t, f, p)
	if p.Status != "reconciliation_required" || p.ChargedMicro != 0 || f.submits.Load() != 1 || p.Shots[0].ReservationID == "" {
		t.Fatal("unknown submission was retried or lost")
	}
}
