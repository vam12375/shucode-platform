package apiapp

import (
	"encoding/json"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestTokonFlashStagedCatalogBecomesAvailableWithDedicatedKey(t *testing.T) {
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
		ID: "tokon-seedance-2.5-flash-720p", Name: "Tokon Seedance 2.5 Flash 720p", Kind: "video",
		ProviderID: provider.ID, Adapter: "ark", UpstreamModel: "seedance-2.5-flash",
		Resolutions: []string{"720p"}, MinDuration: 4, MaxDuration: 30,
		PriceVersion: "v1", PriceMicro: 1000000, BillingUnit: media.BillingUnitSecond,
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
	invalid.Resolutions = []string{"1080p"}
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
				t.Fatalf("inactive Flash route offered or resolved: %v", rows)
			}
			return
		}
		aliases, err := ensureMediaAliases(ctx, f.store, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || aliases[model.ID] == "" || rows[0].(map[string]any)["id"] != aliases[model.ID] ||
			resolveErr != nil || upstream.BaseURL != provider.BaseURL || upstream.Key != "flash-fixture-key" {
			t.Fatalf("active Flash route unavailable: %v, %v", rows, resolveErr)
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
