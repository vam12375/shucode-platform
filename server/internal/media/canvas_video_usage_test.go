package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"testing"

	"github.com/google/uuid"
)

func TestCanvasVideoDeliversAllResultsBeforeTokenReconciliation(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			var err error
			f.video, err = os.ReadFile("testdata/blue.mp4")
			if err != nil {
				t.Fatal(err)
			}
			models, err := f.s.Repo.Models(ctx)
			if err != nil {
				t.Fatal(err)
			}
			m := &models[0]
			m.BillingUnit, m.TokenPriceMicroPerMillion = BillingUnitToken, 100_000_000
			raw, _ := json.Marshal(models)
			if err = f.s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
				t.Fatal(err)
			}
			req := CanvasRequest{Kind: "video", ModelID: m.ID, Prompt: "slow pan", Resolution: "720p", AspectRatio: "16:9", Duration: 5, Count: 2, BoardID: "b", NodeID: "n", WorkspacePath: "/fixture"}
			req.ExpectedQuoteMicro = 2 * mediaVideoQuoteMicro(*m, req.Resolution, req.AspectRatio, req.Duration)
			p, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), req)
			if err != nil {
				t.Fatal(err)
			}
			f.s.Tick(ctx)
			p = current(t, f, p)
			if legacy {
				_, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
					v.Status, v.Error = "reconciliation_required", "provider_usage_missing"
					v.Shots[0].Status, v.Shots[0].Error = v.Status, v.Error
					v.Shots[0].ResultURL = f.server.URL + "/result.mp4"
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			for range 14 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			if p.Status != "completed" || p.Error != "" || p.ChargedMicro != 0 || f.submits.Load() != 2 || f.videoDownloads.Load() != 2 {
				t.Fatalf("before usage status=%s error=%s charged=%d submits=%d downloads=%d", p.Status, p.Error, p.ChargedMicro, f.submits.Load(), f.videoDownloads.Load())
			}
			if legacy && f.queries.Load() != 1 {
				t.Fatalf("queried historical success, queries=%d", f.queries.Load())
			}
			for i, shot := range p.Shots {
				if !p.View().Shots[i].UsagePending || shot.Status != "succeeded" || shot.OutputAssetID == "" || shot.ReservationID == "" {
					t.Fatalf("delivery lost: %+v", shot)
				}
			}
			id := p.Shots[0].OutputAssetID
			for _, outcome := range []string{"video_task", "not_accepted"} {
				if _, err = f.s.Reconcile(ctx, f.team, p.ID, Reconciliation{Version: p.Version, Outcome: outcome, Value: "another-task", Reason: "verified test result"}); err == nil {
					t.Fatalf("accepted outcome %s on delivered asset", outcome)
				}
			}
			for _, tokens := range []int64{0, -1, math.MaxInt64} {
				_, err = f.s.Reconcile(ctx, f.team, p.ID, Reconciliation{Version: p.Version, Outcome: "video_usage", Tokens: tokens, Reason: "verified test usage"})
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("accepted invalid usage %d: %v", tokens, err)
				}
			}
			r := Reconciliation{Version: p.Version, Outcome: "video_usage", Tokens: 1234, Reason: "verified test token usage"}
			p, err = f.s.Reconcile(ctx, f.team, p.ID, r)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.s.Reconcile(ctx, f.team, p.ID, r)
			f.s.Tick(ctx)
			p = current(t, f, p)
			team, _ := f.s.Repo.Store.GetTeam(ctx, f.team)
			if p.Status != "completed" || p.Shots[0].OutputAssetID != id || p.Shots[0].ReservationID != "" || p.Shots[1].ReservationID == "" || p.ChargedMicro != 123400 || team.UsedCredits != "0.00123400" || f.submits.Load() != 2 || f.videoDownloads.Load() != 2 {
				t.Fatalf("after reconciliation: status=%s charged=%d ledger=%s", p.Status, p.ChargedMicro, team.UsedCredits)
			}
			// 模拟补录、账本写入后退出；旧用量不能被另一份补录覆盖，Tick 只需补回项目投影。
			p, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
				return acceptCanvasVideoUsage(v, &v.Shots[1], 4321)
			})
			if err != nil {
				t.Fatal(err)
			}
			inherited := p.Shots[1]
			if err = f.s.Repo.Store.SettleReservation(ctx, inherited.ReservationID, f.s.usage(p, inherited, *m)); err != nil {
				t.Fatal(err)
			}
			_, err = f.s.Reconcile(ctx, f.team, p.ID, Reconciliation{Version: p.Version, Shot: 1, Outcome: "video_usage", Tokens: 1234, Reason: "competing token report"})
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("changed previously accepted evidence: %v", err)
			}
			for range 2 {
				f.s.Tick(ctx)
			}
			p = current(t, f, p)
			team, _ = f.s.Repo.Store.GetTeam(ctx, f.team)
			if p.HasPendingVideoUsage() || p.Status != "completed" || p.Shots[1].OutputAssetID != inherited.OutputAssetID || p.ChargedMicro != 555500 || team.UsedCredits != "0.00555500" || f.submits.Load() != 2 || f.videoDownloads.Load() != 2 {
				t.Fatal("settlement replay changed deliveries or charged more than once")
			}

		})
	}
}

func TestMagiVideoUsageReconciliationAcceptsOutputSeconds(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p := f.project(t)
	p, err := f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Brief.VideoModel = "v"
		v.Brief.Resolution = "1080p"
		m := &v.Models[0]
		m.Adapter, m.UpstreamModel, m.BillingUnit = "toapis", "magi-2", BillingUnitSecond
		m.Resolutions, m.MinDuration, m.MaxDuration = []string{"1080p"}, 4, 30
		m.PriceMicro, m.CostMicro = 50_000_000, 20_000_000
		v.Status, v.Error = "reconciliation_required", "provider_usage_missing"
		shot := &v.Shots[0]
		shot.Status, shot.Error, shot.Stage = "reconciliation_required", "provider_usage_missing", "video"
		shot.VideoTaskID, shot.ResultURL, shot.ReservationID = "task-magi", f.server.URL+"/result.mp4", "reservation-magi"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.s.Reconcile(ctx, f.team, p.ID, Reconciliation{
		Version: p.Version, Shot: 0, Outcome: "video_usage", OutputSeconds: 7, Reason: "已核实 MAGI 输出秒数",
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.Shots[0].ProviderOutputSeconds != 7 || next.Shots[0].ProviderUsageTokens != 0 || next.Shots[0].Status != "video_ready" {
		t.Fatalf("unexpected MAGI reconciliation state: %+v", next.Shots[0])
	}
}
