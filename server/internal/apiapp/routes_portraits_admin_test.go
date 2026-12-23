package apiapp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const portraitPath = "/console/api/media/portraits"

type portraitMock struct {
	broken bool
	calls  int
}

func (m *portraitMock) RoundTrip(req *http.Request) (*http.Response, error) {
	m.calls++
	items := `[{"Id":"g","ProjectName":"demo","Name":"夏季","GroupType":"AIGC"},{"Id":"b","ProjectName":"demo","Name":"冬季","GroupType":"AIGC"}]`
	if req.URL.Query().Get("Action") == "ListAssets" {
		items = `[{"Id":"asset-one","Name":"苏夏","Status":"Active","AssetType":"Image","GroupId":"g","ProjectName":"demo","URL":"https://cdn.volces.com/img.jpg"},{"Id":"asset-two","Name":"小雪","Status":"Processing","AssetType":"Image","GroupId":"g","ProjectName":"demo"},{"Id":"asset-three","Name":"小陈","Status":"Failed","AssetType":"Image","GroupId":"b","ProjectName":"demo"},{"Id":"asset-four","Name":"小王","Status":"Active","AssetType":"Image","GroupId":"b","ProjectName":"demo"}]`
		if m.broken {
			items = "null"
		}
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ResponseMetadata":{"RequestId":"mock"},"Result":{"Items":` + items + `}}`))}, nil
}

func TestPortraitAdminLifecycle(t *testing.T) {
	tenant := newTenantFixture(t)
	f, team, cookie := tenant.apiFixture, tenant.team.ID, tenant.rootCookie
	token := createDeviceTokenForTest(t, f, tenant.member.ID)
	ctx := context.Background()
	tr := &portraitMock{}
	f.deps.Media.Portraits = media.NewPortraitLibrary(f.store, f.deps.SecretBox, tr)
	cipher, _ := f.deps.SecretBox.Encrypt("mock")
	p, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{Name: "test official", BaseURL: "https://ark.cn-beijing.volces.com/api/v3", APIKeyCiphertext: cipher})
	if err != nil {
		t.Fatal(err)
	}
	model := media.Model{ID: "v", Kind: "video", Adapter: "ark", ProviderID: p.ID, UpstreamModel: "doubao-seedance-2-0-260128", Name: "Seedance", Resolutions: []string{"720p"}, Durations: []int{5}, PriceMicro: 1, PriceVersion: "v1"}
	raw, _ := json.Marshal([]media.Model{model})
	if err := f.store.SetConfigValue(ctx, media.ConfigKey, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SaveTeamPolicy(ctx, store.TeamPolicyRecord{TeamID: team, AllowedModelIDs: []string{"v"}}); err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body any, code int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := f.do(method, portraitPath+path, cookie, string(raw))
		if r.Code != code {
			t.Fatalf("%s %s got %d, want %d", method, path, r.Code, code)
		}
		for _, s := range []string{"fixture-ak", "fixture-sk", "ciphertext", "asset-one", "asset-two", "asset-three"} {
			if strings.Contains(r.Body.String(), s) {
				t.Fatal("admin response leaked upstream fields")
			}
		}
		if code != 200 {
			return nil
		}
		return dataOf(t, r)
	}
	settings := func() map[string]any { return do("GET", "", nil, 200) }
	version := settings()["version"]
	draft := map[string]any{"version": version, "project": "demo", "providerId": p.ID, "accessKey": "fixture-ak", "secretKey": "fixture-sk", "grants": []any{}}
	do("POST", "/test", draft, 200)
	if tr.calls != 2 || settings()["configured"] != false {
		t.Fatal("test mutated live state")
	}
	do("PUT", "", draft, 200)
	do("PUT", "", draft, 409)
	stored, _ := f.store.GetConfigValue(ctx, media.PortraitConfigKey)
	if len(stored) == 0 || strings.Contains(string(stored), "fixture-") {
		t.Fatal("invalid storage")
	}
	do("POST", "/sync", nil, 200)
	if do("GET", "/catalog?status=Processing", nil, 200)["total"] != float64(1) || do("GET", "/catalog?groupId=b&q=小陈", nil, 200)["total"] != float64(1) {
		t.Fatal("catalog filters")
	}
	device := func() map[string]any {
		return dataOf(t, agentRouteRequest(t, f, token, "GET", "/api/v1/media/portraits", nil))
	}
	if device()["configured"] != false {
		t.Fatal("implicit access")
	}
	grant := map[string]any{"teamId": team, "groupIds": []string{"g"}, "modelIds": []string{"v"}}
	edit := map[string]any{"project": "demo", "providerId": p.ID, "version": settings()["version"], "grants": []any{grant}}
	grant["modelIds"] = []string{"wrong"}
	do("PUT", "", edit, 400)
	grant["modelIds"] = []string{"v"}
	grant["groupIds"] = []string{}
	do("PUT", "", edit, 400)
	grant["groupIds"] = []string{"g"}
	do("PUT", "", edit, 200)
	items := device()["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "苏夏" {
		t.Fatal("group or status not applied")
	}
	key := items[0].(map[string]any)["key"].(string)
	for _, id := range []string{"canvas", "batch"} {
		project := media.Project{TeamID: team, ID: id, Status: "queued"}
		if id == "canvas" {
			project.Canvas = &media.CanvasRequest{PortraitKey: key, Prompt: "private-data", ModelID: "v"}
		} else {
			project.Agent = &media.AgentGenerationRequest{Entry: "batch", PortraitKey: key, ModelID: "v", RequestID: "operation"}
		}
		data, _ := json.Marshal(project)
		if ok, err := f.store.CompareAndSwapMediaProject(ctx, team, id, nil, data); err != nil || !ok {
			t.Fatal(err)
		}
	}
	usage := do("GET", "/usage?teamId="+team+"&q=苏夏", nil, 200)
	out, _ := json.Marshal(usage)
	if usage["total"] != float64(2) || strings.Contains(string(out), "private-data") || do("GET", "/usage?q=operation", nil, 200)["total"] != float64(1) {
		t.Fatal("usage filter or projection")
	}
	tr.broken = true
	do("POST", "/sync", nil, 503)
	status := settings()
	if status["syncError"] == "" || status["lastSuccess"] == "" {
		t.Fatal("sync health")
	}
	edit["version"], edit["grants"] = status["version"], []any{}
	do("PUT", "", edit, 200)
	if device()["configured"] != false {
		t.Fatal("revocation failed")
	}
	do("DELETE", "", map[string]any{"version": settings()["version"]}, 200)
	if settings()["configured"] != false {
		t.Fatal("disconnect")
	}
}

func TestPortraitPreviewPolicy(t *testing.T) {
	f := newAPIEmptyFixture(t)
	for _, path := range []string{"/console/", "/console/api/media/portraits", "/health"} {
		policy := f.do("GET", path, "", "").Header().Get("Content-Security-Policy")
		if strings.Contains(policy, "img-src 'self' data: https://*.volces.com;") != (path == "/console/") {
			t.Fatalf("preview policy for %s", path)
		}
	}
}

func TestPortraitAdminOnly(t *testing.T) {
	f := newTenantFixture(t)
	for _, r := range []struct{ method, path string }{{"GET", ""}, {"PUT", ""}, {"DELETE", ""}, {"POST", "/test"}, {"POST", "/sync"}, {"GET", "/usage"}, {"GET", "/catalog"}} {
		for _, cookie := range []string{f.memberCookie, f.adminCookie, f.unassignedCookie} {
			if rec := f.do(r.method, portraitPath+r.path, cookie, "{}"); rec.Code != 403 {
				t.Fatalf("%s %s %d", r.method, r.path, rec.Code)
			}
		}
	}
}

func TestPortraitEnvironmentMigrationDuringSync(t *testing.T) {
	f := newTenantFixture(t)
	ctx := context.Background()
	for key, val := range map[string]string{"TEAM_ID": f.team.ID, "ACCESS_KEY_ID": "test-ak", "SECRET_ACCESS_KEY": "test-sk", "PROJECT": "demo", "PROVIDER_ID": "p", "GROUP_IDS": "g"} {
		t.Setenv("ARK_PORTRAIT_"+key, val)
	}
	started, release := make(chan struct{}), make(chan struct{})
	tr := &portraitMock{}
	transport := portraitBlockingTransport{tr, started, release}
	lib := media.NewPortraitLibrary(f.store, f.deps.SecretBox, transport)
	f.deps.Media.Portraits = lib
	before, err := lib.Settings(ctx)
	if err != nil || !before.Environment || !before.Configured {
		t.Fatal("missing fallback", err)
	}
	done := make(chan int, 1)
	go func() { done <- f.do("POST", portraitPath+"/sync", f.rootCookie, "").Code }()
	<-started
	err = lib.Save(ctx, media.PortraitDraft{Version: before.Version, Project: before.Project, Provider: before.Provider, Grants: []media.PortraitGrant{}})
	close(release)
	if code := <-done; err != nil || code != 409 {
		t.Fatal("stale sync accepted", err, code)
	}
	next, err := lib.Settings(ctx)
	if err != nil || next.Environment || !next.Configured || len(next.Grants) != 0 || next.LastSuccess != "" {
		t.Fatal("environment not migrated", err)
	}
	if err := lib.Disconnect(ctx, next.Version); err != nil {
		t.Fatal(err)
	}
	after, err := media.NewPortraitLibrary(f.store, f.deps.SecretBox, tr).Current(ctx)
	if err != nil || after != nil {
		t.Fatal("resurrected environment after restart")
	}
}

type portraitBlockingTransport struct {
	mock             *portraitMock
	started, release chan struct{}
}

func (tr portraitBlockingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Query().Get("Action") == "ListAssetGroups" {
		close(tr.started)
		<-tr.release
	}
	return tr.mock.RoundTrip(r)
}
