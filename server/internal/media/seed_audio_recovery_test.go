package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestSeedAudioRecoveryPreservesEvidenceAndNeverResubmits(t *testing.T) {
	good := narrationFixtureWAV(3)
	for _, tc := range []struct {
		name                    string
		response                string
		status                  int
		wav                     string
		legacyBlob              bool
		missingID, missingUsage bool
	}{
		{name: "success_with_error", response: `"error":{"code":"InternalError"}`},
		{name: "bad_format", response: `"output_format":"mp3"`},
		{name: "bad_result", response: `"content":{"audios":"invalid"}`},
		{name: "wrong_usage_type", response: `"usage":{"duration_ms":"1551"}`, missingUsage: true},
		{name: "missing_id", response: `"id":null`, missingID: true},
		{name: "expired", status: http.StatusForbidden},
		{name: "missing", status: http.StatusNotFound},
		{name: "gone", status: http.StatusGone},
		{name: "redirect", status: http.StatusFound},
		{name: "not_wav", wav: "not a WAV"},
		{name: "failed_probe", wav: "RIFF0000WAVEinvalid"},
		{name: "legacy_unverified_blob", legacyBlob: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			model := BatchAudioConfig{ID: "seed-audio", Name: "Sound", ProviderID: uuid.NewString(), UpstreamModel: "doubao-seed-audio-1-5-261128", PriceMicroPerSecond: 100001, PriceVersion: "v1"}
			raw, _ := json.Marshal(model)
			if err := f.s.Repo.Store.SetConfigValue(ctx, BatchAudioKey, raw); err != nil {
				t.Fatal(err)
			}
			var submits, downloads, replacements atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					submits.Add(1)
					fields := map[string]any{
						"id": "request-token", "output_format": "wav", "error": nil,
						"content": map[string]any{"audios": []any{map[string]any{"url": "http://" + r.Host + "/result"}}},
						"usage":   map[string]int{"duration_ms": 1551, "final_duration_ms": 3000},
					}
					if tc.response != "" {
						if err := json.Unmarshal([]byte("{"+tc.response+"}"), &fields); err != nil {
							t.Error(err)
						}
					}
					_ = json.NewEncoder(w).Encode(fields)
					return
				}
				if r.URL.Path == "/replacement" {
					replacements.Add(1)
					_, _ = w.Write(good)
					return
				}
				downloads.Add(1)
				if tc.status > 0 {
					if tc.status == http.StatusFound {
						w.Header().Set("Location", "/replacement")
					}
					w.WriteHeader(tc.status)
					return
				}
				fmt.Fprint(w, tc.wav)
			}))
			defer server.Close()
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{BaseURL: server.URL, Adapter: "ark", Client: server.Client()}, nil
			}
			if !CompositionAvailable() {
				// Go 工具镜像没有 FFmpeg，仍校验换址前后文件内容。运行镜像直接走生产探针。
				f.s.ReferenceProbe = func(_ context.Context, path string) (ReferenceMetadata, error) {
					raw, err := os.ReadFile(path)
					if err != nil {
						return ReferenceMetadata{}, err
					}
					if !bytes.Equal(raw, good) {
						return ReferenceMetadata{}, errors.New("invalid PCM stream")
					}
					return ReferenceMetadata{DurationSeconds: 3}, nil
				}
			}
			params := AudioParameters{OperationID: uuid.NewString(), ModelID: model.ID, PromptSHA256: batchDigest([]byte("original"))}
			quote, err := f.s.QuoteAudio(ctx, f.team, params)
			if err != nil {
				t.Fatal(err)
			}
			p, err := f.s.CreateAudio(ctx, f.team, f.user, "device", quote, "original")
			if err != nil {
				t.Fatal(err)
			}
			if tc.legacyBlob {
				id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("mendao:batch-audio:v1:"+p.ID)).String()
				if _, _, err := f.s.Blobs.PutWithID(f.team, id, bytes.NewBufferString("RIFF0000WAVEinvalid"), 96<<20); err != nil {
					t.Fatal(err)
				}
			}
			for range 8 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			shot := p.Shots[0]
			if p.Status != "reconciliation_required" || p.ChargedMicro != 0 || shot.Status != p.Status || shot.ReservationID == "" || submits.Load() != 1 {
				t.Fatalf("incorrect admission or status: %s %s, submits=%d", p.Status, shot.Status, submits.Load())
			}
			if !tc.missingID && shot.AudioRequestID != "request-token" || !tc.missingUsage && shot.AudioDurationMS != 1551 {
				t.Fatalf("lost provider evidence: id %q, ms %d", shot.AudioRequestID, shot.AudioDurationMS)
			}
			var expectedDownloads int32
			if tc.response == "" && !tc.legacyBlob {
				expectedDownloads = 1
			}
			if downloads.Load() != expectedDownloads || tc.response == "" && shot.ResultURL != "" {
				t.Fatalf("unexpected downloads=%d or retained invalid URL", downloads.Load())
			}
			check := Reconciliation{Version: p.Version, Shot: 0, Outcome: "not_accepted", Reason: "verified provider result"}
			if _, err := f.s.Reconcile(ctx, f.team, p.ID, check); err == nil {
				t.Fatal("accepted result released as not accepted")
			}
			check.Outcome, check.Value = "audio_result", server.URL+"/replacement"
			if !tc.missingUsage {
				check.AudioDurationMS = 100
				if _, err := f.s.Reconcile(ctx, f.team, p.ID, check); err == nil {
					t.Fatal("verified provider usage could be replaced")
				}
			}
			check.AudioDurationMS = 1551
			if _, err := f.s.Reconcile(ctx, f.team, p.ID, check); err != nil {
				t.Fatal(err)
			}
			for range 8 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			if p.Status != "completed" || p.ChargedMicro != 155102 || p.Shots[0].AudioDurationMS != 1551 || submits.Load() != 1 || replacements.Load() != 1 {
				t.Fatalf("wrong recovery: %s, charged=%d, submits=%d, downloads=%d", p.Status, p.ChargedMicro, submits.Load(), replacements.Load())
			}
			raw, err = os.ReadFile(f.s.Blobs.Path(f.team, p.OutputAssetID))
			if err != nil || !bytes.Equal(raw, good) {
				t.Fatalf("reused corrupt result: %v", err)
			}
			team, err := f.s.Repo.Store.GetTeam(ctx, f.team)
			if err != nil || team.UsedCredits != "0.00155102" {
				t.Fatalf("incorrect ledger settlement: %v %+v", err, team)
			}
		})
	}
}
