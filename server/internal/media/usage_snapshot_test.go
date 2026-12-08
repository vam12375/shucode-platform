package media

import (
	"testing"
	"time"
)

func TestUsageSnapshotForMediaKeepsFrozenUnitAndCost(t *testing.T) {
	s := &Service{}
	p := &Project{UserID: "u", TeamID: "t", CreatedAt: time.Date(2026, 10, 28, 1, 2, 3, 0, time.UTC)}

	image := s.usage(p, Shot{ReservationID: "image", PendingChargeMicro: 30_000_000}, Model{
		ID: "image-model", Kind: "image", PriceMicro: 30_000_000, CostMicro: 10_000_000, PriceVersion: "media-v1",
	})
	if image.PriceSnapshot == nil || image.PriceSnapshot.Sale.Unit != "image" || image.PriceSnapshot.Sale.Quantity != 1 || image.PriceSnapshot.Sale.PerUnit != "0.30000000" {
		t.Fatalf("image snapshot = %+v", image.PriceSnapshot)
	}
	if image.PriceSnapshot.Cost.Status != "estimated" || image.PriceSnapshot.Cost.EstimatedMicro == nil || *image.PriceSnapshot.Cost.EstimatedMicro != 10_000_000 || image.PriceSnapshot.CapturedAt != p.CreatedAt {
		t.Fatalf("image cost snapshot = %+v", image.PriceSnapshot.Cost)
	}

	video := s.usage(p, Shot{ReservationID: "video", PendingChargeMicro: 100_000_000, Plan: ShotPlan{Duration: 5}}, Model{
		ID: "video-model", Kind: "video", PriceMicro: 20_000_000, CostMicro: 5_000_000, PriceVersion: "media-v1",
	})
	if video.PriceSnapshot == nil || video.PriceSnapshot.Sale.Unit != "second" || video.PriceSnapshot.Sale.Quantity != 5 || video.PriceSnapshot.Sale.PerUnit != "0.20000000" {
		t.Fatalf("video snapshot = %+v", video.PriceSnapshot)
	}
	if video.PriceSnapshot.Cost.EstimatedMicro == nil || *video.PriceSnapshot.Cost.EstimatedMicro != 25_000_000 || video.PriceSnapshot.Cost.Rates.PerUnit != "0.05000000" {
		t.Fatalf("video cost snapshot = %+v", video.PriceSnapshot.Cost)
	}
}

func TestUsageSnapshotForVideoReferenceUsesFrozenReferenceRates(t *testing.T) {
	s := &Service{}
	p := &Project{UserID: "u", TeamID: "t", Brief: Brief{GenerationMode: "video_reference"}}
	usage := s.usage(p, Shot{ReservationID: "reference", PendingChargeMicro: 250_000_000, Plan: ShotPlan{Duration: 5}}, Model{
		ID: "video-model", Kind: "video", PriceMicro: 20_000_000, CostMicro: 5_000_000, PriceVersion: "media-v1",
		VideoReference: &VideoReferenceCapability{PriceMicro: 50_000_000, CostMicro: 12_500_000, MaxDurationSeconds: 15, MaxImages: 8},
	})
	if usage.PriceSnapshot == nil || usage.PriceSnapshot.Sale.Unit != "second" || usage.PriceSnapshot.Sale.PerUnit != "0.50000000" {
		t.Fatalf("reference sale snapshot = %+v", usage.PriceSnapshot)
	}
	if usage.PriceSnapshot.Cost.EstimatedMicro == nil || *usage.PriceSnapshot.Cost.EstimatedMicro != 62_500_000 {
		t.Fatalf("reference cost snapshot = %+v", usage.PriceSnapshot.Cost)
	}
}

func TestUsageSnapshotForVideoUsesProviderOutputSeconds(t *testing.T) {
	s := &Service{}
	p := &Project{UserID: "u", TeamID: "t"}
	usage := s.usage(p, Shot{
		ReservationID:         "magi-output-seconds",
		PendingChargeMicro:    500_000_000,
		ProviderOutputSeconds: 5,
		Plan:                  ShotPlan{Duration: 10},
	}, Model{
		ID: "magi-2", Kind: "video", BillingUnit: BillingUnitSecond,
		PriceMicro: 50_000_000, CostMicro: 20_000_000, PriceVersion: "magi-v1",
	})
	if usage.CreditsMicro != 250_000_000 || usage.PriceSnapshot == nil || usage.PriceSnapshot.Sale.Quantity != 5 || usage.PriceSnapshot.Cost.EstimatedMicro == nil || *usage.PriceSnapshot.Cost.EstimatedMicro != 100_000_000 {
		t.Fatalf("actual output seconds were not used: %+v", usage)
	}
}

func TestUsageSnapshotForRequestAndTokenModels(t *testing.T) {
	s := &Service{}
	p := &Project{UserID: "u", TeamID: "t"}
	request := s.usage(p, Shot{ReservationID: "request", PendingChargeMicro: 875_000_000, Plan: ShotPlan{Duration: 15}}, Model{
		ID: "ext", Kind: "video", BillingUnit: BillingUnitRequest, PriceMicro: 875_000_000, CostMicro: 0, PriceVersion: "media-v1",
	})
	if request.PriceSnapshot == nil || request.PriceSnapshot.Sale.Unit != "request" || request.PriceSnapshot.Sale.PerRequest != "8.75000000" || request.PriceSnapshot.Sale.Quantity != 1 {
		t.Fatalf("request snapshot = %+v", request.PriceSnapshot)
	}
	if request.PriceSnapshot.Cost.EstimatedMicro == nil || *request.PriceSnapshot.Cost.EstimatedMicro != 0 {
		t.Fatalf("request cost = %+v", request.PriceSnapshot.Cost)
	}
	token := s.usage(p, Shot{ReservationID: "token", PendingChargeMicro: 840_000_000, ProviderUsageTokens: 120_000, TokenRateMicroPerMillion: 7_000_000_000, TokenCostMicroPerMillion: 4_200_000_000, Plan: ShotPlan{Duration: 5}}, Model{
		ID: "standard", Kind: "video", BillingUnit: BillingUnitToken, TokenPriceMicroPerMillion: 7_000_000_000, TokenCostMicroPerMillion: 4_200_000_000, PriceVersion: "media-v1",
	})
	if token.PriceSnapshot == nil || token.PriceSnapshot.Sale.Unit != "token" || token.PriceSnapshot.Sale.OutputPerMtok != "70.000000" || token.OutputTokens != 120_000 {
		t.Fatalf("token snapshot = %+v", token.PriceSnapshot)
	}
	if token.PriceSnapshot.Cost.EstimatedMicro == nil || *token.PriceSnapshot.Cost.EstimatedMicro != 504_000_000 {
		t.Fatalf("token cost = %+v", token.PriceSnapshot.Cost)
	}
}

func TestUsageSnapshotForRequestTiersRecordsMatchedBand(t *testing.T) {
	s := &Service{}
	p := &Project{UserID: "u", TeamID: "t"}
	model := seedance25ExtModel()
	usage := s.usage(p, Shot{ReservationID: "request-tier", PendingChargeMicro: 1_750_000_000, Plan: ShotPlan{Duration: 20}}, model)
	if usage.PriceSnapshot == nil || usage.PriceSnapshot.Sale.Unit != "request" || usage.PriceSnapshot.Sale.PerRequest != "17.50000000" {
		t.Fatalf("tier sale snapshot = %+v", usage.PriceSnapshot)
	}
	if usage.PriceSnapshot.Cost.EstimatedMicro == nil || *usage.PriceSnapshot.Cost.EstimatedMicro != 1_750_000_000 {
		t.Fatalf("tier cost snapshot = %+v", usage.PriceSnapshot.Cost)
	}
}
