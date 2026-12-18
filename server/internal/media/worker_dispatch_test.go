package media

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestQueuedCompositionRetryRespectsComposePool(t *testing.T) {
	f := setup(t)
	p := &Project{ID: uuid.NewString(), TeamID: f.team, UserID: f.user, Version: 1, Status: "failed", Error: "composition_failed", Shots: []Shot{{Status: "succeeded"}}}
	if err := f.s.Repo.Save(t.Context(), p, nil); err != nil {
		t.Fatal(err)
	}
	retry, err := f.s.Action(t.Context(), f.team, p.ID, p.Version, "retry")
	if err != nil || retry.Status != "queued" || !retry.needsCompose(time.Now()) {
		t.Fatalf("retry must wait for compose pool: project=%+v err=%v", retry, err)
	}
	pools := newMediaWorkerPools()
	for range cap(pools.compose.slots) {
		pools.compose.slots <- struct{}{}
	}
	f.s.tickPools(t.Context(), pools)
	pools.Wait()
	current, err := f.s.Repo.Get(t.Context(), f.team, p.ID)
	if err != nil || current.Version != retry.Version || current.Status != "queued" {
		t.Fatalf("saturated compose pool must not let queued retry run on IO pool: got %+v err=%v", current, err)
	}
	retry.Shots[0].Status = "pending"
	if retry.needsCompose(time.Now()) {
		t.Fatal("unfinished shot must remain on IO pool")
	}
}
