package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/credits"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type tokonRelayTransport struct {
	server *httptest.Server
	base   http.RoundTripper
}

func (t tokonRelayTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host != "tokon.tech" {
		return t.base.RoundTrip(request)
	}
	copy := request.Clone(request.Context())
	target, err := url.Parse(t.server.URL + request.URL.RequestURI())
	if err != nil {
		return nil, err
	}
	copy.URL = target
	copy.Host = target.Host
	return t.base.RoundTrip(copy)
}

func tokonSeedreamFixtureModel(upstream string) Model {
	model := Model{
		ID: "tokon-" + upstream, Name: upstream, Kind: "image", Adapter: "ark", ProviderID: "tokon",
		UpstreamModel: upstream, Resolutions: []string{"1K", "1.5K", "2K"}, PriceVersion: "fixture",
		TokonSeedream: true,
	}
	switch upstream {
	case tokonSeedreamFlashModel:
		model.PriceMicro, model.CostMicro = 84_000_000, 52_500_000
		model.ImagePricing = &ImagePricing{OutputTiers: []ImagePriceTier{{MaxPixels: 8_300_000, PriceMicro: 84_000_000, CostMicro: 52_500_000}}}
	case tokonSeedreamProModel:
		model.PriceMicro, model.CostMicro = 186_000_000, 130_000_000
		model.ImagePricing = &ImagePricing{
			InputPriceMicro: 14_000_000, InputCostMicro: 10_000_000, FreeInputs: 1,
			OutputTiers: []ImagePriceTier{
				{MaxPixels: 2_610_000, PriceMicro: 30_000_000, CostMicro: 20_000_000},
				{MaxPixels: 8_300_000, PriceMicro: 60_000_000, CostMicro: 40_000_000},
			},
		}
	case tokonSeedream55Model:
		model.PriceMicro, model.CostMicro = 442_000_000, 180_000_000
		model.ImagePricing = &ImagePricing{
			InputPriceMicro: 42_500_000, InputCostMicro: 30_000_000,
			OutputTiers: []ImagePriceTier{
				{MaxPixels: 2_610_000, PriceMicro: 110_500_000, CostMicro: 30_000_000},
				{MaxPixels: 4_630_000, PriceMicro: 195_500_000, CostMicro: 55_000_000},
				{MaxPixels: 8_300_000, PriceMicro: 442_000_000, CostMicro: 180_000_000},
			},
		}
	}
	return model
}

func TestTokonSeedreamPricingContractAndValidation(t *testing.T) {
	models := []Model{
		tokonSeedreamFixtureModel(tokonSeedreamFlashModel),
		tokonSeedreamFixtureModel(tokonSeedreamProModel),
		tokonSeedreamFixtureModel(tokonSeedream55Model),
	}
	if err := ValidateModels(models); err != nil {
		t.Fatalf("Tokon Seedream catalog rejected: %v", err)
	}
	if MaxReferenceImages(models[0]) != 10 || MaxReferenceImages(models[1]) != 10 ||
		!slices.Equal(ImageResolutions(models[0]), []string{"1K", "1.5K", "2K"}) {
		t.Fatal("Tokon image resolutions or reference limits are incorrect")
	}
	if PublicImagePricing(models[0]) != nil || PublicImagePricing(models[1]) != nil {
		t.Fatal("5.0 pricing must remain compatible with legacy clients")
	}
	public55 := PublicImagePricing(models[2])
	if public55 == nil || len(public55.OutputTiers) != 2 ||
		public55.OutputTiers[1].MaxPixels != 4_630_000 ||
		public55.OutputTiers[1].PriceMicro != 442_000_000 {
		t.Fatalf("unexpected legacy 5.5 pricing projection: %+v", public55)
	}
	if got := seedream55Quote(models[2], CanvasRequest{Resolution: "2K", AspectRatio: "auto"}, 0); got != 442_000_000 {
		t.Fatalf("conservative 5.5 quote=%d", got)
	}
	invalid := models[1]
	invalid.ImagePricing.FreeInputs = 0
	if ValidateModels([]Model{invalid}) == nil {
		t.Fatal("Pro accepted pricing without one free reference image")
	}
	invalid = models[0]
	invalid.UpstreamModel = "doubao-seedream-5-5-261028"
	if ValidateModels([]Model{invalid}) == nil {
		t.Fatal("mismatched Tokon model and pricing tiers accepted")
	}
}

func TestTokonSeedreamProAgentQuoteUsesConfiguredBudget(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	enabled := true
	provider, err := f.s.Repo.Store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
		Name: TokonSeedreamGroup(tokonSeedreamProModel), BaseURL: "https://tokon.tech/v1",
		Protocol: store.ProtocolOpenAIChatCompletions, APIKeyCiphertext: "fixture-encrypted", Enabled: &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	model := tokonSeedreamFixtureModel(tokonSeedreamProModel)
	model.ProviderID = provider.ID
	raw, _ := json.Marshal([]Model{model})
	if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Repo.Store.SaveTeamPolicy(ctx, store.TeamPolicyRecord{TeamID: f.team, AllowedModelIDs: []string{model.ID}}); err != nil {
		t.Fatal(err)
	}
	request := AgentGenerationRequest{
		RequestID: "tokon-pro-quote", Intent: "generate", Kind: "image", Prompt: "isolated quote",
		AssetIDs: []string{}, ModelID: model.ID, Resolution: "2K", AspectRatio: "auto", Count: 1,
	}
	_, quote, err := f.s.ValidateAgentGeneration(ctx, f.team, request)
	if err != nil {
		t.Fatal(err)
	}
	if quote != model.PriceMicro {
		t.Fatalf("agent quote=%d, configured model budget=%d", quote, model.PriceMicro)
	}
}

func TestTokonSeedream5ImageWorkerSettlesActualUsageAndPixels(t *testing.T) {
	for _, test := range []struct {
		name         string
		upstream     string
		references   int
		inputUsage   int
		pixels       image.Point
		wantPrice    int64
		wantCost     int64
		layers       bool
		missingUsage bool
		missingBase  bool
	}{
		{name: "flash", upstream: tokonSeedreamFlashModel, pixels: image.Pt(1024, 1024), wantPrice: 84_000_000, wantCost: 52_500_000},
		{name: "pro-one-free-reference", upstream: tokonSeedreamProModel, references: 2, inputUsage: 2, pixels: image.Pt(2048, 2048), wantPrice: 74_000_000, wantCost: 50_000_000},
		{name: "pro-missing-usage", upstream: tokonSeedreamProModel, pixels: image.Pt(2048, 2048), missingUsage: true},
		{name: "55-layer-outputs", upstream: tokonSeedream55Model, references: 1, inputUsage: 1, pixels: image.Pt(2048, 2048), wantPrice: 348_500_000, wantCost: 115_000_000, layers: true},
		{name: "55-layer-missing-base", upstream: tokonSeedream55Model, references: 1, inputUsage: 1, pixels: image.Pt(2048, 2048), layers: true, missingBase: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			var providerPath string
			var submitCount atomic.Int64
			enabled := true
			providerName := TokonSeedreamGroup(test.upstream)
			provider, err := f.s.Repo.Store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
				Name: providerName, BaseURL: "https://tokon.tech/v1", Protocol: store.ProtocolOpenAIChatCompletions,
				APIKeyCiphertext: "fixture-encrypted", Enabled: &enabled,
			})
			if err != nil {
				t.Fatal(err)
			}
			oneOutput := pngBytes(t, test.pixels.X, test.pixels.Y)
			layerOutput := pngBytes(t, 1024, 1024)
			var relay *httptest.Server
			relay = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "image/png")
					if r.URL.Path == "/layer.png" {
						_, _ = w.Write(layerOutput)
					} else {
						_, _ = w.Write(oneOutput)
					}
					return
				}
				submitCount.Add(1)
				providerPath = r.URL.Path
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				images := 0
				if raw, ok := body["image"].([]any); ok {
					images = len(raw)
				} else if body["image"] != nil {
					images = 1
				}
				if body["model"] != test.upstream || images != test.references {
					t.Errorf("unexpected upstream image request: %#v", body)
				}
				data := []map[string]any{{"url": relay.URL + "/result.png", "size": imageSize(test.pixels.X, test.pixels.Y), "output_format": "png"}}
				if test.layers {
					baseIndex, layerIndex := 0, 1
					if test.missingBase {
						baseIndex, layerIndex = 1, 2
					}
					data = []map[string]any{
						{"url": relay.URL + "/result.png", "size": imageSize(test.pixels.X, test.pixels.Y), "output_format": "png", "z_index": baseIndex},
						{"url": relay.URL + "/layer.png", "size": "1024x1024", "output_format": "png", "z_index": layerIndex},
					}
				}
				response := map[string]any{"data": data}
				if !test.missingUsage {
					response["usage"] = map[string]int{"input_images": test.inputUsage, "generated_images": len(data)}
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer relay.Close()
			transport := tokonRelayTransport{server: relay, base: http.DefaultTransport}
			f.s.Blobs.Client = &http.Client{Transport: transport}
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{Adapter: "ark", BaseURL: "https://tokon.tech/v1", Key: "fixture", Client: &http.Client{Transport: transport}}, nil
			}

			model := tokonSeedreamFixtureModel(test.upstream)
			model.ProviderID = provider.ID
			raw, _ := json.Marshal([]Model{model})
			if err := f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
				t.Fatal(err)
			}
			assets := make([]string, 0, test.references)
			for index := 0; index < test.references; index++ {
				width, height := 32, 32
				if test.layers {
					width, height = 512, 512
				}
				id, size, err := f.s.Blobs.Put(f.team, bytes.NewReader(pngBytes(t, width, height)), MaxUpload)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.s.Repo.AddAsset(ctx, f.team, Asset{ID: id, Kind: "image", Mime: "image/png", Size: size, Width: width, Height: height}); err != nil {
					t.Fatal(err)
				}
				assets = append(assets, id)
			}
			request := CanvasRequest{
				Kind: "image", ModelID: model.ID, Prompt: "isolated test", AssetIDs: assets,
				Resolution: "2K", AspectRatio: "auto", Count: 1, ExpectedQuoteMicro: model.PriceMicro,
				BoardID: "board", NodeID: "node", WorkspacePath: "/fixture",
			}
			if test.layers {
				request.ImageOptions = &ImageOptions{LayerDecomposition: true, MaxImages: 2}
				request.ExpectedQuoteMicro = seedream55Quote(model, request, test.references)
			}
			project, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), request)
			if err != nil {
				t.Fatal(err)
			}
			for range 6 {
				f.s.Tick(ctx)
			}
			project = current(t, f, project)
			wantStatus := "completed"
			if test.missingUsage || test.missingBase {
				wantStatus = "reconciliation_required"
			}
			if project.Status != wantStatus || project.ChargedMicro != test.wantPrice ||
				project.Shots[0].ImageCostMicro != test.wantCost || providerPath != "/v1/images/generations" || submitCount.Load() != 1 {
				t.Fatalf("status=%s charged=%d cost=%d path=%s", project.Status, project.ChargedMicro, project.Shots[0].ImageCostMicro, providerPath)
			}
			team, err := f.s.Repo.Store.GetTeam(ctx, f.team)
			if err != nil || team.UsedCredits != credits.FormatMicroCredits(test.wantPrice) || team.ReservedCredits != "0.00000000" {
				t.Fatalf("usage not settled exactly once: %+v err=%v", team, err)
			}
		})
	}
}

func TestTokonSeedream55LayersRequireBaseOutput(t *testing.T) {
	for _, test := range []struct {
		name    string
		indexes []*int
		valid   bool
	}{
		{"base-and-layer", []*int{intPointer(0), intPointer(1)}, true},
		{"missing-base", []*int{intPointer(1), intPointer(2)}, false},
		{"duplicate", []*int{intPointer(0), intPointer(1), intPointer(1)}, false},
		{"missing-index", []*int{intPointer(0), nil}, false},
		{"out-of-range", []*int{intPointer(0), intPointer(100)}, false},
	} {
		outputs := make([]ImageOutput, len(test.indexes))
		for index, zIndex := range test.indexes {
			outputs[index].ZIndex = zIndex
		}
		base, valid := tokonSeedreamLayerBase(outputs)
		if valid != test.valid || valid && outputs[base].ZIndex == nil || valid && *outputs[base].ZIndex != 0 {
			t.Errorf("%s: base=%d valid=%v", test.name, base, valid)
		}
	}
}

func intPointer(value int) *int {
	return &value
}

func imageSize(width, height int) string {
	return fmt.Sprintf("%dx%d", width, height)
}

func pngBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
