package apiapp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/gatewaystats"
)

func TestGatewayStatsRootScopeAndFreshness(t *testing.T) {
	f := newTenantFixture(t)
	const path = "/console/api/ops/gateway-stats"
	for _, cookie := range []string{f.adminCookie, f.memberCookie, f.unassignedCookie} {
		if rec := f.do("GET", path, cookie, ""); rec.Code != 403 {
			t.Fatalf("non-root: %d", rec.Code)
		}
	}
	if rec := f.do("GET", path, "", ""); rec.Code != 401 {
		t.Fatalf("anonymous: %d", rec.Code)
	}
	read := func(status string) string {
		t.Helper()
		rec := f.do("GET", path+"?path=ignored", f.rootCookie, "")
		if rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") || !strings.Contains(rec.Body.String(), `"status":"`+status+`"`) {
			t.Fatalf("want %s, got %d: %s", status, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	read("unconfigured")
	file := filepath.Join(t.TempDir(), "private-path.json")
	f.deps.Env.GatewayStatsFile = file
	read("missing")
	s := gatewaystats.Snapshot{SampledAt: f.deps.Now(), Limit: 10, Active: 7, Streams: 5, Stalled: 2, Interrupted: 1}
	payload, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(payload[:len(payload)-1], []byte(`,"extra":"private-field"}`)...), 0600); err != nil {
		t.Fatal(err)
	}
	live := read("live")
	if strings.Contains(live, "private-field") || !strings.Contains(live, `"active":7`) || !strings.Contains(live, `"egressMbps":null`) || !strings.Contains(live, `"validForMs":`) {
		t.Fatal(live)
	}
	for _, offset := range []time.Duration{-5 * time.Second, time.Hour} {
		s.SampledAt = f.deps.Now().Add(offset)
		if err := gatewaystats.Write(file, s); err != nil {
			t.Fatal(err)
		}
		if stale := read("stale"); strings.Contains(stale, "snapshot") || strings.Contains(stale, "active") {
			t.Fatal(stale)
		}
	}
	if err := os.WriteFile(file, []byte("malformed-private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	rec := f.do("GET", path, f.rootCookie, "")
	if rec.Code != 503 || strings.Contains(rec.Body.String(), "private") || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatal(rec.Body.String())
	}
}
