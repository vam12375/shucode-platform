package apiapp

import (
	"encoding/json"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonSeedanceStagedCatalogRequiresActiveChannel(t *testing.T) {
	for _, tc := range []struct {
		upstream, resolution, unsupported string
	}{
		{"seedance-2.5-flash", "720p", "1080p"},
		{"doubao-seedance-2-6", "4k", "480p"},
		{"doubao-seedance-2-6-flash", "1080p", "4k"},
	} {
		t.Run(tc.upstream, func(t *testing.T) {
			testTokonSeedanceChannel(t, tc.upstream, tc.resolution, tc.unsupported)
		})
	}
}

func testTokonSeedanceChannel(t *testing.T, upstream, resolution, unsupported string) {
	t.Helper()
	f := newTenantFixture(t)
	ctx := t.Context()
	provider, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: "Tokon Flash fixture", BaseURL: "https://tokon.tech/v1",
		Protocol: store.ProtocolOpenAIChatCompletions, Enabled: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.CreateUpstreamProvider(ctx, storeProviderInput("other fixture"))
	if err != nil {
		t.Fatal(err)
	}
	model := media.Model{
		ID: "tokon-" + upstream + "-" + resolution, Name: "Tokon Seedance " + resolution, Kind: "video",
		ProviderID: provider.ID, Adapter: "ark", UpstreamModel: upstream,
		Resolutions: []string{resolution}, MinDuration: 4, MaxDuration: 30,
		PriceVersion: "v1", PriceMicro: 1000000, BillingUnit: media.BillingUnitSecond,
	}
	if upstream != "seedance-2.5-flash" {
		model.PriceMicro, model.BillingUnit = 0, media.BillingUnitToken
		model.TokenPriceMicroPerMillion, model.TokenCostMicroPerMillion = 100000000, 70000000
		model.VideoReference = &media.VideoReferenceCapability{
			MaxDurationSeconds: 30, MaxAudioSeconds: 30, MaxImages: 8,
			TokenPriceMicroPerMillion: 50000000, TokenCostMicroPerMillion: 35000000,
		}
	}
	const consolePath = "/console/api/media/models"
	version := f.do("GET", consolePath, f.rootCookie, "").Header().Get("X-Media-Catalog-Version")
	save := func(model media.Model) int {
		raw, _ := json.Marshal([]media.Model{model})
		return f.doForge("PUT", consolePath, f.rootCookie, string(raw), map[string]string{
			"Origin": f.deps.Env.PublicAPIOrigin, "Sec-Fetch-Site": "same-origin", "If-Match": version,
		}).Code
	}
	invalid := model
	invalid.ProviderID = other.ID
	if code := save(invalid); code != 400 {
		t.Fatalf("foreign provider accepted: %d", code)
	}
	invalid = model
	invalid.Routes = []media.ModelRoute{{ProviderID: other.ID, Priority: 1, Weight: 1, Enabled: true}}
	if code := save(invalid); code < 400 || code >= 500 {
		t.Fatalf("alternate provider accepted: %d", code)
	}
	invalid = model
	invalid.Resolutions = []string{unsupported}
	if code := save(invalid); code < 400 || code >= 500 {
		t.Fatalf("unsupported resolution accepted: %d", code)
	}
	if code := save(model); code != 200 {
		t.Fatalf("staged catalog rejected: %d", code)
	}
	token := createDeviceTokenForTest(t, f.apiFixture, f.member.ID)
	checkAvailable := func(want bool) {
		t.Helper()
		rec := sourceRequest(f.apiFixture, token, "GET", "/api/v1/media/overview", nil)
		if rec.Code != 200 {
			t.Fatalf("overview: %d %s", rec.Code, rec.Body.String())
		}
		rows := dataOf(t, rec)["models"].([]any)
		upstream, resolveErr := f.deps.Media.Provider(ctx, model)
		if !want {
			if len(rows) != 0 || resolveErr == nil {
				t.Fatalf("inactive Seedance route offered or resolved: %v", rows)
			}
			return
		}
		aliases, err := ensureMediaAliases(ctx, f.store, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || aliases[model.ID] == "" || rows[0].(map[string]any)["id"] != aliases[model.ID] ||
			resolveErr != nil || upstream.BaseURL != provider.BaseURL || upstream.Key != "flash-fixture-key" {
			t.Fatalf("active Seedance route unavailable: %v, %v", rows, resolveErr)
		}
		if model.BillingUnit == media.BillingUnitToken {
			row := rows[0].(map[string]any)
			ref := row["videoReference"].(map[string]any)
			caps := row["canvasCapabilities"].(map[string]any)
			if row["billingUnit"] != "token" || row["tokenPriceMicroPerMillion"] != float64(model.TokenPriceMicroPerMillion) ||
				ref["tokenPriceMicroPerMillion"] != float64(model.VideoReference.TokenPriceMicroPerMillion) ||
				row["tokenCostMicroPerMillion"] != nil || ref["tokenCostMicroPerMillion"] != nil || row["providerId"] != nil ||
				row["maxDuration"] != float64(30) || caps["audioOnlyReference"] != true || caps["returnLastFrame"] != true {
				t.Fatalf("unexpected public catalog: %v", row)
			}
		}
	}
	patch := func(body string) {
		t.Helper()
		if rec := f.do("PATCH", "/console/api/providers/"+provider.ID, f.rootCookie, body); rec.Code != 200 {
			t.Fatalf("provider update: %d %s", rec.Code, rec.Body.String())
		}
	}
	checkAvailable(false)
	patch(`{"enabled":true}`)
	checkAvailable(false)
	patch(`{"apiKey":"flash-fixture-key"}`)
	checkAvailable(true)
	patch(`{"enabled":false}`)
	checkAvailable(false)
}
