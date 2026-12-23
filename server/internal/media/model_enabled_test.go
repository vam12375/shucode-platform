package media

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func setCatalogModelEnabled(t *testing.T, s *Service, id string, enabled bool) {
	t.Helper()
	ctx := context.Background()
	models, _, err := s.Repo.ModelCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range models {
		if models[i].ID != id {
			continue
		}
		models[i].Enabled = &enabled
		raw, err := json.Marshal(models)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Repo.Store.SetConfigValue(ctx, ConfigKey, raw); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("catalog model %s missing", id)
}

func TestDisabledMediaModelRejectsNewSubmissionsAndSettlesAcceptedShot(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	r := canvasRequest(t, f)
	p, err := f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), r)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.QuoteBatch(ctx, f.team, batchParameters())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Tick(ctx)
	if f.submits.Load() != 1 {
		t.Fatal("first shot was not submitted")
	}
	setCatalogModelEnabled(t, f.s, r.ModelID, false)
	if _, err = f.s.CreateCanvas(ctx, f.team, f.user, "", uuid.NewString(), r); !errors.Is(err, errModelNotConfigured) {
		t.Fatalf("new canvas request with disabled model: %v", err)
	}
	if _, err = f.s.CreateBatch(ctx, f.team, f.user, "", q, "original", nil); !errors.Is(err, ErrBatchModel) {
		t.Fatalf("previously quoted batch with disabled model: %v", err)
	}
	for range 8 {
		f.s.Tick(ctx)
	}
	p = current(t, f, p)
	if p.Status != "failed" || p.Error != errModelNotConfigured.Error() || p.Shots[0].Status != "succeeded" || p.Shots[1].Status != "failed" || p.ChargedMicro != 10_000_000 || f.submits.Load() != 1 {
		t.Fatalf("disabled model project=%+v, submits=%d", p.View(), f.submits.Load())
	}
	if _, err = f.s.Action(ctx, f.team, p.ID, p.Version, "retry"); !errors.Is(err, errModelNotConfigured) {
		t.Fatalf("retry with disabled model: %v", err)
	}
	setCatalogModelEnabled(t, f.s, r.ModelID, true)
	if _, err = f.s.Action(ctx, f.team, p.ID, p.Version, "retry"); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		f.s.Tick(ctx)
	}
	p = current(t, f, p)
	if p.Status != "completed" || p.ChargedMicro != 20_000_000 || f.submits.Load() != 2 {
		t.Fatalf("re-enabled model project=%+v, submits=%d", p.View(), f.submits.Load())
	}
}

func TestDisabledMediaModelBlocksGenerationFromExistingReview(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p := f.project(t)
	p, err := f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
		v.Status = "review"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	setCatalogModelEnabled(t, f.s, p.Brief.VideoModel, false)
	if _, err = f.s.Action(ctx, f.team, p.ID, p.Version, "generate"); !errors.Is(err, errModelNotConfigured) {
		t.Fatalf("generation from review with disabled model: %v", err)
	}
	if latest := current(t, f, p); latest.Status != "review" || latest.Version != p.Version {
		t.Fatalf("review changed despite rejected generation: %+v", latest.View())
	}
}
