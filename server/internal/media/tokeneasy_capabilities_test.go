package media

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func fixtureTokenEasyModel() Model {
	return Model{
		ID: "tokeneasy-seedance-2.5-flash-720p", Name: "TokenEasy Seedance 2.5 Flash", Kind: "video",
		ProviderID: "provider", Adapter: tokenEasyAdapter, UpstreamModel: tokenEasyFlashUpstream,
		Resolutions: []string{"720p"}, MinDuration: 4, MaxDuration: 30, GenerateAudio: true, PriceVersion: "v1",
		BillingUnit: BillingUnitToken, TokenCostMicroPerMillion: 100, TokenPriceMicroPerMillion: 200,
		VideoReference: &VideoReferenceCapability{MaxDurationSeconds: 30, MaxImages: 8, TokenCostMicroPerMillion: 50, TokenPriceMicroPerMillion: 100},
	}
}

func TestTokenEasyModelCapabilities(t *testing.T) {
	m := fixtureTokenEasyModel()
	if err := ValidateModels([]Model{m}); err != nil {
		t.Fatalf("valid TokenEasy catalog rejected: %v", err)
	}
	c := CanvasCapabilitiesFor(m)
	if c == nil || !slices.Equal(c.Modes, []string{"frames", "multimodal"}) || c.MaxImages != 10 || c.MaxVideos != 5 || c.MaxTotalReferences != 15 || c.MaxVideoSeconds != 30 || c.MaxAudios != 0 || c.MaxAudioSeconds != 0 || c.ReturnLastFrame || !c.GenerateAudio {
		t.Fatalf("unexpected TokenEasy capabilities: %+v", c)
	}
	if MaxReferenceImages(m) != 1 || !slices.Equal(ModelAspectRatios(m), append([]string{"auto"}, fixedVideoRatios...)) {
		t.Fatal("unexpected TokenEasy frame limit or ratios")
	}
	m.MinDuration, m.MaxDuration, m.Durations = 0, 0, []int{4, 5, 10, 15}
	if normalized := NormalizeSeedanceDuration(m); normalized.MinDuration != 4 || normalized.MaxDuration != 30 || len(normalized.Durations) != 0 {
		t.Fatalf("TokenEasy duration wasn't normalized: %+v", normalized)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Model)
	}{
		{"wrong model", func(m *Model) { m.UpstreamModel = "doubao-seedance-2-5-flash-261115" }},
		{"wrong kind", func(m *Model) { m.Kind = "image" }},
		{"unsupported resolution", func(m *Model) { m.Resolutions = []string{"1080p"} }},
		{"unsupported duration", func(m *Model) { m.MaxDuration = 31 }},
		{"unsupported audio reference", func(m *Model) { m.VideoReference.MaxAudioSeconds = 15 }},
		{"unsupported reference duration", func(m *Model) { m.VideoReference.MaxDurationSeconds = 31 }},
		{"no reference token price", func(m *Model) { m.VideoReference.TokenPriceMicroPerMillion = 0; m.VideoReference.PriceMicro = 1 }},
		{"wrong billing unit", func(m *Model) {
			m.BillingUnit = BillingUnitSecond
			m.PriceMicro = 1
			m.TokenPriceMicroPerMillion, m.TokenCostMicroPerMillion = 0, 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fixtureTokenEasyModel()
			tc.mutate(&m)
			if err := ValidateModels([]Model{m}); err == nil {
				t.Fatal("invalid TokenEasy catalog accepted")
			}
		})
	}
}

func TestTokenEasyCanvasCapabilitiesRejectUnsupportedParameters(t *testing.T) {
	m := fixtureTokenEasyModel()
	flag := true
	for _, tc := range []struct {
		name, mode             string
		images, videos, audios int
		returnLastFrame        *bool
		wantErr                bool
	}{
		{name: "text"},
		{name: "first frame", mode: "frames", images: 1},
		{name: "first and last frame", mode: "frames", images: 2, wantErr: true},
		{name: "legacy first and last frame", images: 2, wantErr: true},
		{name: "reference image and video", mode: "multimodal", images: 10, videos: 5},
		{name: "too many images", mode: "multimodal", images: 11, wantErr: true},
		{name: "too many videos", mode: "multimodal", images: 1, videos: 6, wantErr: true},
		{name: "audio reference", mode: "multimodal", images: 1, audios: 1, wantErr: true},
		{name: "return last frame", mode: "frames", returnLastFrame: &flag, wantErr: true},
		{name: "video in frames mode", mode: "frames", images: 1, videos: 1, wantErr: true},
		{name: "legacy video reference", images: 8, videos: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := CanvasRequest{Kind: "video", ReferenceMode: tc.mode, Resolution: "720p", AspectRatio: "9:16", Duration: 30, ReturnLastFrame: tc.returnLastFrame}
			r.AssetIDs, r.VideoReferences, r.AudioAssetIDs = make([]string, tc.images), make([]CanvasVideoReference, tc.videos), make([]string, tc.audios)
			if err := validateCanvasOptions(m, r); (err != nil) != tc.wantErr {
				t.Fatalf("want error=%v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestTokenEasyInsufficientUpstreamBalanceReleasesAdmission(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	m := fixtureTokenEasyModel()
	raw, err := json.Marshal([]Model{m})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != tokenEasyVideoPath {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"Tenant account balance is insufficient to cover this call.","type":"invalid_request_error","param":null,"code":"10005"},"trace_id":"fixture-trace"}`))
	}))
	defer upstream.Close()
	f.s.Provider = func(context.Context, Model) (Provider, error) {
		return Provider{Adapter: tokenEasyAdapter, BaseURL: upstream.URL, Client: upstream.Client()}, nil
	}
	r := CanvasRequest{Kind: "video", ModelID: m.ID, Prompt: "controlled test", Resolution: "720p", AspectRatio: "16:9", Duration: 5, Count: 1, BoardID: "b", NodeID: "n", WorkspacePath: "/fixture"}
	r.ExpectedQuoteMicro = mediaVideoQuoteMicro(m, r.Resolution, r.AspectRatio, r.Duration)
	p, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), r)
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		f.s.Tick(ctx)
	}
	p = current(t, f, p)
	shot := p.Shots[0]
	if requests != 1 || p.Status != "failed" || p.ChargedMicro != 0 || shot.Error != "provider_rejected" || shot.ReservationID != "" || shot.VideoTaskID != "" || shot.ProviderError == nil || shot.ProviderError.Code != "10005" || shot.ProviderError.Category != "quota" {
		t.Fatalf("upstream quota rejection was not closed: project=%s charge=%d shot=%+v requests=%d", p.Status, p.ChargedMicro, shot, requests)
	}
	team, err := f.s.Repo.Store.GetTeam(ctx, f.team)
	if err != nil || team.UsedCredits != "0.00000000" || team.ReservedCredits != "0.00000000" {
		t.Fatalf("upstream quota rejection changed platform balance: team=%+v err=%v", team, err)
	}
}
