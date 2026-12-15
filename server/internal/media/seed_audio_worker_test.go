package media

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func queueAudioFixture(t *testing.T, f *fixture, count int) []*Project {
	t.Helper()
	m := BatchAudioConfig{ID: "audio", Name: "Sound", ProviderID: uuid.NewString(), UpstreamModel: "doubao-seed-audio-1-5-261128", PriceMicroPerSecond: 20000, PriceVersion: "v1"}
	raw, _ := json.Marshal(m)
	if err := f.s.Repo.Store.SetConfigValue(t.Context(), BatchAudioKey, raw); err != nil {
		t.Fatal(err)
	}
	var out []*Project
	for i := range count {
		r := batchParameters()
		if i%2 == 0 {
			q, err := f.s.QuoteAudio(t.Context(), f.team, AudioParameters{OperationID: r.OperationID, ModelID: m.ID, PromptSHA256: r.PromptSHA256})
			if err != nil {
				t.Fatal(err)
			}
			p, err := f.s.CreateAudio(t.Context(), f.team, f.user, "device", q, "original")
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		} else {
			r.Kind, r.Resolution, r.AspectRatio, r.Duration, r.ModelID = "audio", "wav", "", 5, m.ID
			out = append(out, createBatch(t, f, r, nil))
		}
	}
	return out
}

func TestSeedAudioWorkerBoundedWithoutBlockingOtherMedia(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	canvasRequest(t, f)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	started := make(chan struct{}, 10)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		w.Header().Set("X-Request-ID", "request-fixture")
		w.WriteHeader(503)
	}))
	defer upstream.Close()
	original := f.s.Provider
	f.s.Provider = func(ctx context.Context, m Model) (Provider, error) {
		if m.Kind == "audio" {
			return Provider{Client: upstream.Client(), BaseURL: upstream.URL}, nil
		}
		return original(ctx, m)
	}
	projects := queueAudioFixture(t, f, 7)
	pool := newAudioWorkers()
	defer pool.Wait()
	defer unblock()
	done := make(chan struct{})
	go func() { f.s.tick(ctx, pool); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sync provider blocked the media worker")
	}
	for range 5 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("expected 5 concurrent calls")
		}
	}
	image := createBatch(t, f, batchParameters(), nil)
	f.s.tick(ctx, pool)
	if f.submits.Load() != 1 || calls.Load() != 5 {
		t.Fatal("audio starved image or exceeded concurrency")
	}
	unblock()
	pool.Wait()
	for range 9 {
		f.s.tick(ctx, pool)
		pool.Wait()
	}
	if calls.Load() != 7 || current(t, f, image).Status != "completed" {
		t.Fatal("lost a deferred task or repeated generation")
	}
	for _, p := range projects {
		got := current(t, f, p)
		if got.Status != "reconciliation_required" || got.ChargedMicro != 0 || len(got.ProviderDiagnostics) != 1 {
			t.Fatalf("unknown result: %s", got.Status)
		}
		d := got.ProviderDiagnostics[0]
		if d.Kind != "audio" || d.Stage != "audio_submit" || d.ModelID != "audio" || d.ProviderID != p.Models[0].ProviderID || d.RequestID != "request-fixture" {
			t.Fatalf("misattributed audio diagnostic: %+v", d)
		}
	}
	usage, err := f.s.Repo.Store.ListUsage(ctx, store.UsageFilter{TeamID: f.team})
	if err != nil || len(usage) != 1 || usage[0].Model != "media:i" {
		t.Fatal("unexpected debit for unconfirmed audio")
	}
}

func TestSeedAudioProviderRejectionAndInterruptedSubmission(t *testing.T) {
	f := setup(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(422)
	}))
	defer upstream.Close()
	f.s.Provider = func(context.Context, Model) (Provider, error) {
		return Provider{Client: upstream.Client(), BaseURL: upstream.URL}, nil
	}
	p := queueAudioFixture(t, f, 1)[0]
	for range 6 {
		f.s.Tick(t.Context())
	}
	p = current(t, f, p)
	if calls.Load() != 1 || p.Status != "failed" || p.ChargedMicro != 0 || p.Shots[0].ReservationID != "" || p.Error != "provider_rejected" || len(p.ProviderDiagnostics) != 1 || p.ProviderDiagnostics[0].Kind != "audio" {
		t.Fatal("wrong definitive rejection")
	}
	p = queueAudioFixture(t, f, 1)[0]
	_, err := f.s.Mutate(t.Context(), f.team, p.ID, p.Version, func(p *Project) error {
		p.Shots[0].Status = "audio_submitting"
		p.Shots[0].Stage = "audio"
		p.Shots[0].ReservationID = uuid.NewString()
		p.Status = "running"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		f.s.Tick(t.Context())
	}
	p = current(t, f, p)
	if calls.Load() != 1 || p.Status != "reconciliation_required" || p.ChargedMicro != 0 || p.Shots[0].ReservationID == "" {
		t.Fatal("interrupted submission was repeated")
	}
}

func TestSeedAudioConcurrentAdmissionAndCrossWorkerReplay(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	p := queueAudioFixture(t, f, 1)[0]
	params := AudioParameters{OperationID: uuid.NewString(), ModelID: p.Agent.ModelID, PromptSHA256: batchDigest([]byte("original"))}
	q, err := f.s.QuoteAudio(ctx, f.team, params)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.CreateBatch(ctx, f.team, f.user, "device", q, "original", nil); err == nil {
		t.Fatal("standalone quote accepted as batch")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			if _, err := f.s.CreateAudio(ctx, f.team, f.user, "device", q, "original"); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	other := *f.s
	other.WorkerID = uuid.NewString()
	f.unknown = true
	for range 5 {
		wg.Go(func() { f.s.Tick(ctx) })
		wg.Go(func() { other.Tick(ctx) })
		wg.Wait()
	}
	a, err := f.s.GetAudio(ctx, f.team, f.user, params.OperationID)
	if err != nil || a == nil || a.Status != "reconciliation_required" || a.ID == p.ID || f.submits.Load() != 2 {
		t.Fatal("one provider call expected per distinct operation")
	}
	if otherUser, err := f.s.GetAudio(ctx, f.team, "other", params.OperationID); err != nil || otherUser != nil {
		t.Fatal("operation leaked across users")
	}
	if otherTeam, err := f.s.GetAudio(ctx, "other", f.user, params.OperationID); err != nil || otherTeam != nil {
		t.Fatal("operation leaked across teams")
	}
}
