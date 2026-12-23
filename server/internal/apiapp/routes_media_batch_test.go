package apiapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestBatchQuoteAndReceiptAreDeviceScopeAndModelBound(t *testing.T) {
	f, token, team := setupAgentRouteFixture(t)
	f.deps.Media.Provider = func(context.Context, media.Model) (media.Provider, error) { return media.Provider{}, nil }
	scope := agentRouteRequest(t, f, token, http.MethodGet, batchBase+"/scope", nil)
	if scope.Code != 200 || dataOf(t, scope)["teamId"] != team || len(dataOf(t, scope)) != 2 {
		t.Fatal("scope must not depend on catalog")
	}
	const base = "/api/v1/media/batch"
	catalog := agentRouteRequest(t, f, token, http.MethodGet, base+"/catalog", nil)
	if catalog.Code != 200 {
		t.Fatalf("catalog %d", catalog.Code)
	}
	m := dataOf(t, catalog)["models"].([]any)[0].(map[string]any)
	if m["id"] == "agent-image" {
		t.Fatal("exposed internal model")
	}
	id := uuid.NewString()
	r := map[string]any{"operationId": id, "kind": "image", "modelId": m["id"], "resolution": "2K", "aspectRatio": "1:1", "duration": 0, "promptSha256": fmt.Sprintf("%x", sha256.Sum256([]byte("original"))), "referenceSha256": []string{}}
	quote := agentRouteRequest(t, f, token, "POST", base+"/generations/quote", r)
	if quote.Code != 200 {
		t.Fatalf("quote %s", quote.Body.String())
	}
	q := dataOf(t, quote)
	body := map[string]any{"operationId": id, "prompt": "original", "assetIds": []string{}, "expectedQuoteMicro": q["quoteMicro"], "confirmationToken": q["confirmationToken"]}
	ctx := context.Background()
	device, err := f.store.FindDeviceTokenByHash(ctx, crypto.HashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	other := createAgentRouteDevice(t, f, device.UserID)
	if rec := agentRouteRequest(t, f, other, "POST", base+"/generations", body); rec.Code != 409 {
		t.Fatal("other device")
	}
	models, _ := f.deps.Media.Repo.Models(ctx)
	models[0].PriceMicro++
	changePrice := func() {
		raw, _ := json.Marshal(models)
		if err := f.store.SetConfigValue(ctx, media.ConfigKey, raw); err != nil {
			t.Fatal(err)
		}
	}
	changePrice()
	if rec := agentRouteRequest(t, f, token, "POST", base+"/generations", body); rec.Code != 409 {
		t.Fatalf("changed price %s", rec.Body.String())
	}
	models[0].PriceMicro--
	changePrice()
	for range 2 {
		rec := agentRouteRequest(t, f, token, "POST", base+"/generations", body)
		if rec.Code != 200 || dataOf(t, rec)["status"] != "queued" {
			t.Fatalf("submit %s", rec.Body.String())
		}
		if _, exists := dataOf(t, rec)["chargedMicro"]; exists {
			t.Fatal("unsettled charged zero")
		}
	}
	accepted, err := f.deps.Media.GetBatch(ctx, team, device.UserID, id)
	if err != nil || accepted == nil {
		t.Fatal("batch missing")
	}
	legacy := "/api/v1/media/projects/" + accepted.ID
	if agentRouteRequest(t, f, token, "GET", legacy, nil).Code == 200 || agentRouteRequest(t, f, token, "POST", legacy+"/cancel", map[string]any{"version": 1}).Code == 200 {
		t.Fatal("legacy project access")
	}
	view := agentRouteRequest(t, f, token, "GET", "/api/v1/media/overview", nil)
	if view.Code != 200 || strings.Contains(view.Body.String(), accepted.ID) || strings.Contains(view.Body.String(), id) {
		t.Fatalf("legacy overview leaked batch or failed %d", view.Code)
	}
	f.deps.Now = func() time.Time { return time.Now().Add(6 * time.Minute) }
	if rec := agentRouteRequest(t, f, token, "POST", base+"/generations", body); rec.Code != 409 {
		t.Fatal("expired confirmation")
	}
	if rec := agentRouteRequest(t, f, token, "GET", base+"/generations/"+id, nil); rec.Code != 200 {
		t.Fatal("reconciliation requires new consent")
	}
}

func TestBatchAudioRootConditionalConfiguration(t *testing.T) {
	f := newTenantFixture(t)
	ctx := context.Background()
	const path = "/console/api/media/batch-audio"
	if f.do("GET", path, f.adminCookie, "").Code == 200 {
		t.Fatal("root only")
	}
	initial := f.do("GET", path, f.rootCookie, "")
	version := initial.Header().Get("X-Media-Catalog-Version")
	if initial.Code != 200 || version == "" || !json.Valid(initial.Body.Bytes()) {
		t.Fatalf("missing initial version: %d %s", initial.Code, initial.Body.String())
	}
	input := storeProviderInput("audio fixture")
	input.BaseURL = "https://example.test/api/v3"
	provider, err := f.store.CreateUpstreamProvider(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	config := media.BatchAudioConfig{ID: "audio-v1", Name: "Sound", ProviderID: provider.ID, UpstreamModel: "doubao-seed-audio-1-5-261128", PriceMicroPerSecond: 100001, CostMicroPerSecond: 10000, PriceVersion: "v1"}
	save := func(match string, value any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(value)
		return f.doForge("PUT", path, f.rootCookie, string(raw), map[string]string{"Origin": f.deps.Env.PublicAPIOrigin, "Sec-Fetch-Site": "same-origin", "If-Match": match})
	}
	if save("", config).Code != 428 {
		t.Fatal("missing version")
	}
	saved := save(version, config)
	if saved.Code != 200 || save(version, config).Code != 409 {
		t.Fatalf("conflict handling: %s", saved.Body.String())
	}
	stored, err := f.deps.Media.BatchAudio(ctx)
	if err != nil || stored == nil || *stored != config {
		t.Fatalf("wrong config %+v %v", stored, err)
	}
	next := saved.Header().Get("X-Media-Catalog-Version")
	config.PriceMicroPerSecond = 0
	if save(next, config).Code != 422 || save(next, nil).Code != 200 {
		t.Fatal("invalid or disabled config")
	}
	if value, err := f.deps.Media.BatchAudio(ctx); err != nil || value != nil {
		t.Fatal("config was not cleared")
	}
}

func TestBatchMediaPolicyUsesPublicAliasesAndPersistsInternalNames(t *testing.T) {
	f := newTenantFixture(t)
	ctx := context.Background()
	const imageID, audioID = "private-image", "private-audio"
	image := media.Model{ID: imageID, Name: "Public image", Kind: "image", ProviderID: uuid.NewString(), Adapter: "ark", UpstreamModel: "upstream", Resolutions: []string{"2K"}, PriceMicro: 100000, PriceVersion: "v1"}
	audio := media.BatchAudioConfig{ID: audioID, Name: "Public sound", ProviderID: uuid.NewString(), UpstreamModel: "doubao-seed-audio-1-5-261128", PriceMicroPerSecond: 100001, CostMicroPerSecond: 10000, PriceVersion: "v1"}
	for key, value := range map[string]any{media.ConfigKey: []media.Model{image}, media.BatchAudioKey: audio} {
		raw, _ := json.Marshal(value)
		if err := f.store.SetConfigValue(ctx, key, raw); err != nil {
			t.Fatal(err)
		}
	}
	path := "/console/api/teams/" + f.team.ID + "/policy"
	get := func() string {
		rec := f.do("GET", path, f.adminCookie, "")
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "private-") {
			t.Fatalf("private media ID exposed on read, status %d", rec.Code)
		}
		return rec.Body.String()
	}
	raw := get()
	aliases, err := ensureMediaAliases(ctx, f.store, nil)
	if err != nil || aliases[imageID] == "" || aliases[audioID] == "" || !strings.Contains(raw, aliases[imageID]) || !strings.Contains(raw, aliases[audioID]) || !strings.Contains(raw, "音频 · Public sound") {
		t.Fatal("policy missing public aliases")
	}
	put := func(version int, id string) *httptest.ResponseRecorder {
		return f.do("PUT", path, f.adminCookie, fmt.Sprintf(`{"expectedRevision":%d,"allowedModelIds":[%q]}`, version, id))
	}
	if put(0, audioID).Code != 400 {
		t.Fatal("private name accepted")
	}
	saved := put(0, aliases[audioID])
	if saved.Code != 200 || strings.Contains(saved.Body.String(), audioID) || !strings.Contains(saved.Body.String(), aliases[audioID]) {
		t.Fatalf("bad snapshot %s", saved.Body.String())
	}
	policy, err := f.store.GetTeamPolicy(ctx, f.team.ID)
	if err != nil || !store.TeamModelAllowed(policy, audioID) || store.TeamModelAllowed(policy, imageID) {
		t.Fatal("rule did not constrain media")
	}
	if err := f.store.SetConfigValue(ctx, media.BatchAudioKey, []byte("null")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(get(), aliases[audioID]) || put(1, aliases[imageID]).Code != 200 || put(2, aliases[audioID]).Code != 400 {
		t.Fatal("retired audio handling")
	}
}

func TestPortraitRouteDisabledByDefault(t *testing.T) {
	f, token, team := setupAgentRouteFixture(t)
	f.deps.Media.Portraits = nil
	reply := agentRouteRequest(t, f, token, "GET", "/api/v1/media/portraits?refresh=1", nil)
	data := dataOf(t, reply)
	if reply.Code != 200 || data["configured"] != false || data["teamId"] != team || len(data["items"].([]any)) != 0 || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected disabled state")
	}
}
