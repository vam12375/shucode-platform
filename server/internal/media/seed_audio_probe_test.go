package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestSeedAudioProbeAndArchivePCM(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	// 16 kHz 单声道 440 Hz 纯音由本地构造，成品 2500 ms 与原始计费 1701 ms 分开验证。
	wav := narrationFixtureWAV(2.5)
	for _, entry := range []string{"audio", "batch"} {
		t.Run(entry, func(t *testing.T) {
			ctx := t.Context()
			f := setup(t)
			f.s.ReferenceProbe = nil // 使用生产 ProbeReferenceAudio。
			model := BatchAudioConfig{
				ID: "audio-pcm", Name: "PCM", ProviderID: uuid.NewString(), UpstreamModel: "doubao-seed-audio-1-5-261128",
				PriceMicroPerSecond: 100001, CostMicroPerSecond: 20003, PriceVersion: "v1",
			}
			raw, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.Repo.Store.SetConfigValue(ctx, BatchAudioKey, raw); err != nil {
				t.Fatal(err)
			}
			var submissions, downloads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "POST /api/v3/contents/generations":
					submissions.Add(1)
					fmt.Fprintf(w, `{"id":"pcm","output_format":"wav","content":{"audios":[{"url":"http://%s/output.wav"}]},"usage":{"duration_ms":1701,"final_duration_ms":2500}}`, req.Host)
				case "GET /output.wav":
					downloads.Add(1)
					w.Header().Set("Content-Type", "audio/wav")
					_, _ = w.Write(wav)
				default:
					t.Error("unexpected upstream route")
					http.NotFound(w, req)
				}
			}))
			defer server.Close()
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{BaseURL: server.URL + "/api/v3", Adapter: "ark", Client: server.Client()}, nil
			}
			var project *Project
			if entry == "batch" {
				params := batchParameters()
				params.Kind, params.ModelID, params.Resolution, params.AspectRatio, params.Duration = "audio", model.ID, "wav", "", 30
				project = createBatch(t, f, params, nil)
			} else {
				const prompt = "生成单频纯音"
				quote, err := f.s.QuoteAudio(ctx, f.team, AudioParameters{
					OperationID: uuid.NewString(), ModelID: model.ID, PromptSHA256: batchDigest([]byte(prompt)),
				})
				if err != nil {
					t.Fatal(err)
				}
				project, err = f.s.CreateAudio(ctx, f.team, f.user, "device", quote, prompt)
				if err != nil {
					t.Fatal(err)
				}
			}
			f.s.Tick(ctx)
			shot := current(t, f, project).Shots[0]
			if shot.Status != "audio_generated" || shot.ReservationID == "" || shot.AudioDurationMS != 1701 || downloads.Load() != 0 {
				t.Fatalf("missing evidence before archive: %s, duration=%d", shot.Status, shot.AudioDurationMS)
			}
			// 由另一 worker 从已有结果继续，验证恢复时只取原件。
			f.s.WorkerID = uuid.NewString()
			for range 8 {
				f.s.Tick(ctx)
			}
			project = current(t, f, project)
			if project.Status != "completed" || project.OutputAssetID == "" || project.ChargedMicro != 170102 || submissions.Load() != 1 || downloads.Load() != 1 {
				t.Fatalf("status=%s, charge=%d, submissions=%d, downloads=%d", project.Status, project.ChargedMicro, submissions.Load(), downloads.Load())
			}
			archived, err := os.ReadFile(f.s.Blobs.Path(f.team, project.OutputAssetID))
			if err != nil || !bytes.Equal(archived, wav) {
				t.Fatalf("archived PCM differs from downloaded bytes: %v", err)
			}
			assets, err := f.s.Repo.Assets(ctx, f.team)
			if err != nil {
				t.Fatal(err)
			}
			var output Asset
			for _, asset := range assets {
				if asset.ID == project.OutputAssetID {
					output = asset
				}
			}
			if !output.Internal || output.Kind != "audio" || output.Mime != "audio/wav" || output.DurationSeconds != 2.5 ||
				output.Size != int64(len(wav)) || output.Checksum != fmt.Sprintf("%x", sha256.Sum256(wav)) {
				t.Fatalf("incorrect probed archive: %+v", output)
			}
			usage, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
			if err != nil || len(usage) != 1 || usage[0].RequestID != "media:"+shot.ReservationID || usage[0].CreditsMicro != 170102 ||
				usage[0].PriceSnapshot == nil || usage[0].PriceSnapshot.Cost.EstimatedMicro == nil || *usage[0].PriceSnapshot.Cost.EstimatedMicro != 34026 {
				t.Fatalf("incorrect usage or cost for 1701ms: %+v, %v", usage, err)
			}
		})
	}
}
