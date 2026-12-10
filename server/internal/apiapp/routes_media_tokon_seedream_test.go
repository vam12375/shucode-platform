package apiapp

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonSeedreamCatalogIsolatesGroupCredentials(t *testing.T) {
	f := newTenantFixture(t)
	ctx := t.Context()
	create := func(name, baseURL string) *store.UpstreamProviderRecord {
		t.Helper()
		provider, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
			Name: name, BaseURL: baseURL, Protocol: store.ProtocolOpenAIChatCompletions, Enabled: boolPointer(false),
		})
		if err != nil {
			t.Fatal(err)
		}
		return provider
	}
	group50 := create("Tokon 7折Seedream", "https://tokon.tech/api/v3")
	group55 := create("Tokon 8.5折Seedream 5.5", "https://tokon.tech/v1")
	direct := create("Ark fixture", "https://ark.example.test/api/v3")
	flash := media.Model{
		ID: "tokon-flash", Name: "Seedream 5.0 Flash", Kind: "image", Adapter: "ark",
		ProviderID: group50.ID, UpstreamModel: "doubao-seedream-5-0-flash-260915", TokonSeedream: true,
		BillingUnit: "image", Resolutions: []string{"1K", "1.5K", "2K"}, PriceVersion: "fixture", PriceMicro: 84_000_000, CostMicro: 52_500_000,
		ImagePricing: &media.ImagePricing{OutputTiers: []media.ImagePriceTier{{MaxPixels: 8_300_000, PriceMicro: 84_000_000, CostMicro: 52_500_000}}},
	}
	pro := flash
	pro.ID, pro.Name, pro.UpstreamModel = "tokon-pro", "Seedream 5.0 Pro", "doubao-seedream-5-0-pro-260628"
	pro.ImagePricing = &media.ImagePricing{InputPriceMicro: 14_000_000, InputCostMicro: 10_000_000, FreeInputs: 1, OutputTiers: []media.ImagePriceTier{
		{MaxPixels: 2_610_000, PriceMicro: 210_000_000, CostMicro: 20_000_000}, {MaxPixels: 8_300_000, PriceMicro: 420_000_000, CostMicro: 40_000_000},
	}}
	pro.PriceMicro = 420_000_000 + int64(media.MaxReferenceImages(pro)-1)*pro.ImagePricing.InputPriceMicro
	pro.CostMicro = 40_000_000 + int64(media.MaxReferenceImages(pro)-1)*pro.ImagePricing.InputCostMicro
	model55 := flash
	model55.ID, model55.Name, model55.UpstreamModel = "tokon-55", "Seedream 5.5", "doubao-seedream-5-5-261028"
	model55.ProviderID = group55.ID
	model55.PriceMicro = 442_000_000
	model55.CostMicro = 180_000_000
	model55.ImagePricing = &media.ImagePricing{InputPriceMicro: 42_500_000, InputCostMicro: 30_000_000, OutputTiers: []media.ImagePriceTier{
		{MaxPixels: 2_610_000, PriceMicro: 110_500_000, CostMicro: 30_000_000}, {MaxPixels: 4_630_000, PriceMicro: 195_500_000, CostMicro: 55_000_000},
		{MaxPixels: 8_300_000, PriceMicro: 442_000_000, CostMicro: 180_000_000},
	}}
	legacy := flash
	legacy.ID, legacy.ProviderID, legacy.TokonSeedream, legacy.ImagePricing = "legacy-flash", direct.ID, false, nil
	legacy.Resolutions = []string{"2K", "3K", "4K"}
	const consolePath = "/console/api/media/models"
	save := func(models ...media.Model) int {
		t.Helper()
		version := f.do("GET", consolePath, f.rootCookie, "").Header().Get(mediaCatalogVersionHeader)
		raw, err := json.Marshal(models)
		if err != nil {
			t.Fatal(err)
		}
		return f.doForge("PUT", consolePath, f.rootCookie, string(raw), map[string]string{
			"Origin": f.deps.Env.PublicAPIOrigin, "Sec-Fetch-Site": "same-origin", "If-Match": version,
		}).Code
	}
	check := func(model media.Model, code int) {
		t.Helper()
		if got := save(model); got != code {
			t.Fatalf("model %s returned %d, want %d", model.ID, got, code)
		}
	}
	invalid := flash
	invalid.ProviderID = group55.ID
	check(invalid, http.StatusBadRequest)
	invalid = model55
	invalid.ProviderID = group50.ID
	check(invalid, http.StatusBadRequest)
	invalid = flash
	invalid.ProviderID = direct.ID
	check(invalid, http.StatusBadRequest)
	invalid = flash
	invalid.Routes = []media.ModelRoute{{ProviderID: group55.ID, Priority: 1, Weight: 1}}
	check(invalid, http.StatusBadRequest)
	invalid = legacy
	invalid.ProviderID = group50.ID
	check(invalid, http.StatusBadRequest)
	invalid = legacy
	invalid.UpstreamModel = "unrelated-image"
	invalid.ProviderID = group55.ID
	check(invalid, http.StatusBadRequest)
	invalid.ProviderID = direct.ID
	invalid.Routes = []media.ModelRoute{{ProviderID: group50.ID, Priority: 1, Weight: 1, Enabled: true}}
	check(invalid, http.StatusBadRequest)
	if got := save(flash, pro, model55, legacy); got != http.StatusOK {
		t.Fatalf("valid staged catalog returned %d", got)
	}

	token := createDeviceTokenForTest(t, f.apiFixture, f.member.ID)
	aliases, err := ensureMediaAliases(ctx, f.store, []string{flash.ID, pro.ID, model55.ID, legacy.ID})
	if err != nil {
		t.Fatal(err)
	}
	visible := func(expected ...media.Model) {
		t.Helper()
		re := sourceRequest(f.apiFixture, token, "GET", "/api/v1/media/overview", nil)
		if re.Code != http.StatusOK {
			t.Fatalf("media overview returned %d: %s", re.Code, re.Body.String())
		}
		rows := dataOf(t, re)["models"].([]any)
		if len(rows) != len(expected) {
			t.Fatalf("visible catalog has %d models, want %d", len(rows), len(expected))
		}
		for i, model := range expected {
			row := rows[i].(map[string]any)
			if row["id"] != aliases[model.ID] || row["billingUnit"] != nil || row["providerId"] != nil || row["tokonSeedream"] != nil {
				t.Fatalf("invalid public image entry %+v", row)
			}
		}
	}
	update := func(providerID string, body string) {
		t.Helper()
		if re := f.do("PATCH", "/console/api/providers/"+providerID, f.rootCookie, body); re.Code != http.StatusOK {
			t.Fatalf("provider update returned %d: %s", re.Code, re.Body.String())
		}
	}
	visible(legacy)
	if _, err := f.deps.Media.Provider(ctx, pro); err == nil {
		t.Fatal("unconfigured provider resolved")
	}
	update(group50.ID, `{"apiKey":"group-50-fixture"}`)
	visible(legacy)
	update(group50.ID, `{"enabled":true}`)
	visible(flash, pro, legacy)
	update(group55.ID, `{"apiKey":"group-55-fixture"}`)
	visible(flash, pro, legacy)
	update(group55.ID, `{"enabled":true}`)
	visible(flash, pro, model55, legacy)
	for _, model := range []media.Model{flash, pro, model55} {
		provider, err := f.deps.Media.Provider(ctx, model)
		wantKey := "group-50-fixture"
		if model.ProviderID == group55.ID {
			wantKey = "group-55-fixture"
		}
		if err != nil || provider.Key != wantKey || provider.BaseURL != "https://tokon.tech/v1" {
			t.Fatalf("unexpected provider for %s", model.ID)
		}
	}
	invalid = model55
	invalid.ProviderID = group50.ID
	if _, err := f.deps.Media.Provider(ctx, invalid); err == nil {
		t.Fatal("wrong group provider resolved")
	}
	invalid = legacy
	invalid.UpstreamModel, invalid.ProviderID = "unrelated-image", group55.ID
	if _, err := f.deps.Media.Provider(ctx, invalid); err == nil {
		t.Fatal("dedicated provider resolved for unrelated model")
	}
	update(group50.ID, `{"enabled":false}`)
	visible(model55, legacy)
}
