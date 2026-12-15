package apiapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const audioTestPath = "/api/v1/media/audio"
const audioTestPrompt = "  @音频1：早安，欢迎收听。  "

type audioFixture struct {
	f                  *apiFixture
	token, team, alias string
	config             media.BatchAudioConfig
	submits, downloads atomic.Int32
}

func (a *audioFixture) call(t *testing.T, method, path string, body any, status int) map[string]any {
	t.Helper()
	rec := agentRouteRequest(t, a.f, a.token, method, audioTestPath+path, body)
	if rec.Code != status {
		t.Fatalf("%s %s: got %d, want %d", method, path, rec.Code, status)
	}
	if status != 200 {
		return nil
	}
	for _, hidden := range []string{a.config.ID, a.config.ProviderID, a.config.UpstreamModel, "127.0.0.1", "upstream-request", "fixture-secret", "costMicro", "providerId"} {
		if strings.Contains(rec.Body.String(), hidden) {
			t.Fatal("private audio data exposed")
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("response can be cached")
	}
	return dataOf(t, rec)
}
func (a *audioFixture) save(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(a.config)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.f.store.SetConfigValue(t.Context(), media.BatchAudioKey, raw); err != nil {
		t.Fatal(err)
	}
}

func newAudioFixture(t *testing.T) *audioFixture {
	t.Helper()
	f, token, team := newUserConfigPolicyFixture(t)
	a := &audioFixture{f: f, token: token, team: team}
	ctx := t.Context()
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v3/contents/generations":
			a.submits.Add(1)
			var req map[string]any
			if r.Header.Get("Authorization") != "Bearer fixture-secret" || json.NewDecoder(r.Body).Decode(&req) != nil {
				t.Error("bad authentication or JSON")
				return
			}
			content, _ := json.Marshal(req["content"])
			cfg, _ := json.Marshal(req["audio_config"])
			if len(req) != 4 || req["model"] != "doubao-seed-audio-1-5-261128" || req["output_format"] != "wav" ||
				string(content) != `[{"text":"  @音频1：早安，欢迎收听。  ","type":"text"},{"audio_url":{"url":"speaker://zh_female_vv_uranus_bigtts"},"role":"reference_audio","type":"audio_url"}]` ||
				string(cfg) != `{"loudness_rate":100,"pitch_rate":-12,"sample_rate":48000,"speech_rate":-50}` {
				t.Errorf("unexpected Seed Audio payload %v", req)
			}
			fmt.Fprintf(w, `{"id":"upstream-request","content":{"audios":[{"url":"%s/result"}]},"output_format":"wav","usage":{"duration_ms":25080,"final_duration_ms":24990}}`, upstream.URL)
		case "GET /result":
			if r.Header.Get("Authorization") != "" {
				t.Error("forwarded credential")
			}
			a.downloads.Add(1)
			w.Write([]byte("RIFF0000WAVEtest"))
		default:
			t.Error("unexpected upstream route")
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(upstream.Close)
	input := storeProviderInput("audio fixture")
	input.BaseURL = upstream.URL + "/api/v3"
	var err error
	input.APIKeyCiphertext, err = f.deps.SecretBox.Encrypt("fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := f.store.CreateUpstreamProvider(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	s := f.deps.Media
	f.deps.HTTPClient = upstream.Client()
	s.Provider = NewMediaService(f.deps).Provider
	s.Blobs.Root = t.TempDir()
	s.Blobs.Client = upstream.Client()
	s.ReferenceProbe = func(context.Context, string) (media.ReferenceMetadata, error) {
		return media.ReferenceMetadata{DurationSeconds: 24.99}, nil
	}
	s.ArchiveCanvasOutput = func(context.Context, media.CanvasArchiveInput) media.CanvasTeamAssetArchive {
		t.Error("unexpected team publish")
		return media.CanvasTeamAssetArchive{}
	}
	a.config = media.BatchAudioConfig{ID: "internal-audio-v1", Name: "Sound", ProviderID: provider.ID, UpstreamModel: "doubao-seed-audio-1-5-261128", PriceMicroPerSecond: 100001, CostMicroPerSecond: 20000, PriceVersion: "v1"}
	a.save(t)
	catalog := a.call(t, "GET", "/catalog", nil, 200)
	models := catalog["models"].([]any)
	if len(models) != 1 || catalog["teamId"] != team {
		t.Fatal("wrong catalog")
	}
	m := models[0].(map[string]any)
	a.alias, _ = m["modelId"].(string)
	if !strings.HasPrefix(a.alias, "mm_") || m["priceMicroPerSecond"] != float64(100001) || m["outputFormat"] != "wav" || m["maxDurationMs"] != float64(360000) {
		t.Fatal("bad public audio model")
	}
	return a
}

func (a *audioFixture) params() map[string]any {
	return map[string]any{"operationId": uuid.NewString(), "modelId": a.alias, "promptSha256": fmt.Sprintf("%x", sha256.Sum256([]byte(audioTestPrompt))), "audioConfig": map[string]any{"pitchRate": -12, "sampleRate": 48000, "speechRate": -50, "loudnessRate": 100, "speakerIds": []string{"zh_female_vv_uranus_bigtts"}}}
}
func (a *audioFixture) confirm(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	q := a.call(t, "POST", "/generations/quote", r, 200)
	if q["operationId"] != r["operationId"] || q["quoteMicro"] != float64(360*a.config.PriceMicroPerSecond) || q["expiresAt"] == nil || q["confirmationToken"] == nil {
		t.Fatal("invalid audio quote")
	}
	return map[string]any{"operationId": r["operationId"], "prompt": audioTestPrompt, "expectedQuoteMicro": q["quoteMicro"], "confirmationToken": q["confirmationToken"]}
}
func TestSeedAudioStandaloneGeneration(t *testing.T) {
	a := newAudioFixture(t)
	r := a.params()
	body := a.confirm(t, r)
	path := "/generations/" + r["operationId"].(string)
	for range 2 {
		queued := a.call(t, "POST", "/generations", body, 200)
		if queued["status"] != "queued" || queued["chargedMicro"] != nil || queued["assetId"] != nil {
			t.Fatal("premature settlement")
		}
	}
	if a.submits.Load() != 0 {
		t.Fatal("submitted before worker")
	}
	f := a.f
	if err := f.store.SetConfigValue(t.Context(), media.BatchAudioKey, []byte("null")); err != nil {
		t.Fatal(err)
	}
	if len(a.call(t, "GET", "/catalog", nil, 200)["models"].([]any)) != 0 {
		t.Fatal("retired model visible")
	}
	for range 10 {
		f.deps.Media.Tick(t.Context())
	}
	final := a.call(t, "GET", path, nil, 200)
	if final["status"] != "completed" || final["chargedMicro"] != float64(2508026) || final["billedDurationMs"] != float64(25080) || final["assetId"] == nil {
		t.Fatalf("unexpected receipt %+v", final)
	}
	if again := a.call(t, "POST", "/generations", body, 200); !maps.Equal(final, again) {
		t.Fatal("lost idempotent receipt")
	}
	output := audioTestPath + path + "/output/" + final["assetId"].(string)
	rec := agentRouteRequest(t, f, a.token, "GET", output, nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "audio/wav" || rec.Body.String() != "RIFF0000WAVEtest" || rec.Header().Get("X-Content-SHA256") != fmt.Sprintf("%x", sha256.Sum256(rec.Body.Bytes())) {
		t.Fatal("wrong WAV download")
	}
	a.call(t, "GET", path+"/output/"+uuid.NewString(), nil, 404)
	other, err := f.store.CreateUser(t.Context(), store.UserInput{Email: "audio-test@example.test", DisplayName: "Other", PasswordHash: "x", Role: store.RoleUser})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(t.Context(), a.team, other.ID, store.MemberRoleMember); err != nil {
		t.Fatal(err)
	}
	otherToken := createAgentRouteDevice(t, f, other.ID)
	for _, url := range []string{audioTestPath + path, output} {
		if agentRouteRequest(t, f, otherToken, "GET", url, nil).Code != 404 {
			t.Fatal("other team member can access audio")
		}
	}
	records, err := f.store.ListUsage(t.Context(), store.UsageFilter{TeamID: a.team})
	if err != nil || len(records) != 1 || records[0].Model != "media:"+a.config.ID || records[0].CreditsMicro != 2508026 || records[0].PriceSnapshot == nil || records[0].PriceSnapshot.Cost.EstimatedMicro == nil || *records[0].PriceSnapshot.Cost.EstimatedMicro != 501600 || a.submits.Load() != 1 || a.downloads.Load() != 1 {
		t.Fatalf("bad ledger or duplicate call: %v, count %d", err, len(records))
	}
}

func TestSeedAudioConfirmationIsolation(t *testing.T) {
	a := newAudioFixture(t)
	f := a.f
	r := a.params()
	body := a.confirm(t, r)
	op := r["operationId"].(string)
	path := "/generations/" + op
	batchParams := map[string]any{"operationId": op, "kind": "audio", "modelId": a.alias, "resolution": "wav", "aspectRatio": "", "duration": 10, "promptSha256": r["promptSha256"], "referenceSha256": []string{}}
	bq := agentRouteRequest(t, f, a.token, "POST", batchBase+"/generations/quote", batchParams)
	if bq.Code != 200 {
		t.Fatalf("batch quote %d", bq.Code)
	}
	wrong := maps.Clone(body)
	wrong["assetIds"] = []string{}
	if agentRouteRequest(t, f, a.token, "POST", batchBase+"/generations", wrong).Code != 409 {
		t.Fatal("audio ticket accepted as batch")
	}
	batchToken := dataOf(t, bq)["confirmationToken"]
	for k, v := range map[string]any{"confirmationToken": batchToken, "expectedQuoteMicro": 1, "operationId": uuid.NewString()} {
		mismatch := maps.Clone(body)
		mismatch[k] = v
		a.call(t, "POST", "/generations", mismatch, 409)
	}
	changed := maps.Clone(body)
	changed["prompt"] = strings.TrimSpace(audioTestPrompt)
	a.call(t, "POST", "/generations", changed, 422)
	user := a.call(t, "GET", "/catalog", nil, 200)["userId"].(string)
	if agentRouteRequest(t, f, createAgentRouteDevice(t, f, user), "POST", audioTestPath+"/generations", body).Code != 409 {
		t.Fatal("token crossed devices")
	}
	a.config.PriceVersion = "v2"
	a.save(t)
	a.call(t, "POST", "/generations", body, 409)
	a.config.PriceVersion = "v1"
	a.save(t)
	a.call(t, "POST", "/generations", body, 200)
	if agentRouteRequest(t, f, a.token, "GET", batchBase+path, nil).Code != 404 {
		t.Fatal("batch exposed audio")
	}
	wrong["confirmationToken"] = batchToken
	if agentRouteRequest(t, f, a.token, "POST", batchBase+"/generations", wrong).Code != 200 {
		t.Fatal("same operation id in batch should be independent")
	}
	p, err := f.deps.Media.GetAudio(t.Context(), a.team, user, op)
	if err != nil || p == nil || p.Agent.Entry != "audio" || p.Agent.Duration != 0 {
		t.Fatal("incorrect source or fake duration")
	}
	if agentRouteRequest(t, f, a.token, "GET", "/api/v1/media/projects/"+p.ID, nil).Code != 404 {
		t.Fatal("generic project exposed audio")
	}
	delete(r, "audioConfig")
	a.call(t, "POST", "/generations", a.confirm(t, r), 409)
	f.deps.Now = func() time.Time { return time.Now().Add(6 * time.Minute) }
	a.call(t, "POST", "/generations", body, 409)
	a.call(t, "GET", path, nil, 200)
}

func TestSeedAudioAccessAndValidation(t *testing.T) {
	a := newAudioFixture(t)
	if agentRouteRequest(t, a.f, "", "GET", audioTestPath+"/catalog", nil).Code != 401 {
		t.Fatal("unauthenticated catalog")
	}
	for _, cfg := range []any{
		map[string]int{"sampleRate": 22050}, map[string]int{"sampleRate": 0},
		map[string]int{"pitchRate": 13}, map[string]int{"speechRate": -51}, map[string]int{"loudnessRate": 101}, map[string]any{"speakerIds": []string{"file://private"}}, map[string]any{"speakerIds": []string{"https://example.test"}}, map[string]any{"speakerIds": []string{"a", "b", "c", "d", "e", "f", "g"}}} {
		r := a.params()
		r["audioConfig"] = cfg
		a.call(t, "POST", "/generations/quote", r, 422)
	}
	for _, k := range []string{"duration", "prompt", "model", "assetIds", "teamId", "kind", "output_format", "include"} {
		r := a.params()
		r[k] = "invalid"
		a.call(t, "POST", "/generations/quote", r, 400)
	}
	for k, v := range map[string]string{"operationId": "bad", "modelId": a.config.ID, "promptSha256": "fake"} {
		r := a.params()
		r[k] = v
		a.call(t, "POST", "/generations/quote", r, 422)
	}
	for _, prompt := range []string{"   ", strings.Repeat("字", 10001)} {
		r := a.params()
		r["promptSha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(prompt)))
		b := a.confirm(t, r)
		b["prompt"] = prompt
		a.call(t, "POST", "/generations", b, 422)
	}
	r := a.params()
	body := a.confirm(t, r)
	if _, err := a.f.store.SaveTeamPolicy(t.Context(), store.TeamPolicyRecord{TeamID: a.team, AllowedModelIDs: []string{"model-a"}}); err != nil {
		t.Fatal(err)
	}
	if len(a.call(t, "GET", "/catalog", nil, 200)["models"].([]any)) != 0 {
		t.Fatal("disallowed audio visible")
	}
	a.call(t, "POST", "/generations/quote", r, 422)
	a.call(t, "POST", "/generations", body, 422)
	if a.submits.Load() != 0 {
		t.Fatal("unexpected submission")
	}
}

func TestSeedAudioNoBalanceNoUpstream(t *testing.T) {
	a := newAudioFixture(t)
	zero := "0"
	if _, err := a.f.store.UpdateTeam(t.Context(), a.team, store.UpdateTeamPatch{QuotaCredits: &zero}); err != nil {
		t.Fatal(err)
	}
	r := a.params()
	a.call(t, "POST", "/generations", a.confirm(t, r), 200)
	for range 5 {
		a.f.deps.Media.Tick(t.Context())
	}
	final := a.call(t, "GET", "/generations/"+r["operationId"].(string), nil, 200)
	if final["status"] != "failed" || final["error"] != "insufficient_credits" || final["chargedMicro"] != float64(0) || a.submits.Load() != 0 {
		t.Fatalf("failed admission: %v", final)
	}
}

func TestSeedAudioChannelChangesAndDeadline(t *testing.T) {
	a := newAudioFixture(t)
	ctx := t.Context()
	s := a.f.deps.Media
	m, err := s.AudioModel(ctx, a.team)
	if err != nil || m == nil {
		t.Fatal("missing audio model")
	}
	checkDeadline := func(want time.Duration) {
		t.Helper()
		upstream, err := s.Provider(ctx, *m)
		if err != nil || upstream.Client.Timeout != want || upstream.Client == a.f.deps.HTTPClient || upstream.Client.Transport != a.f.deps.HTTPClient.Transport {
			t.Fatal("wrong channel timeout or transport")
		}
	}
	checkDeadline(8 * time.Minute)
	patch := func(p store.UpdateUpstreamProviderPatch) {
		t.Helper()
		if _, err := a.f.store.UpdateUpstreamProvider(ctx, a.config.ProviderID, p); err != nil {
			t.Fatal(err)
		}
	}
	short := int64(135000)
	patch(store.UpdateUpstreamProviderPatch{ProvideTimeoutMs: true, TimeoutMs: &short})
	checkDeadline(135 * time.Second)
	consent := a.confirm(t, a.params())
	disabled := false
	patch(store.UpdateUpstreamProviderPatch{Enabled: &disabled})
	if len(a.call(t, "GET", "/catalog", nil, 200)["models"].([]any)) != 0 {
		t.Fatal("disabled provider visible")
	}
	a.call(t, "POST", "/generations", consent, 422)
	enabled := true
	wrongURL := "https://example.test/v1"
	patch(store.UpdateUpstreamProviderPatch{Enabled: &enabled, BaseURL: &wrongURL})
	if len(a.call(t, "GET", "/catalog", nil, 200)["models"].([]any)) != 0 {
		t.Fatal("invalidated API prefix still usable")
	}
	if a.submits.Load() != 0 {
		t.Fatal("attempted to submit to unavailable channel")
	}
}
