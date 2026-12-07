package apiapp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
)

func TestConversationShareAccessAndPublication(t *testing.T) {
	f := newAPIEmptyFixture(t)
	owner := newTeamAssetTestActor(t, f, "创建者")
	other := newTeamAssetTestActor(t, f, "其他账号")
	anonymous := teamAssetTestActor{}
	request := func(actor teamAssetTestActor, method, path string, body any, status, code int) map[string]any {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := teamAssetTestRequest(f, actor, method, "/api/v1/shares"+path, "application/json", bytes.NewReader(raw))
		var envelope struct {
			Code int
			Msg  *string
			Data map[string]any
		}
		if json.Unmarshal(w.Body.Bytes(), &envelope) != nil || w.Code != status || envelope.Code != code || envelope.Msg == nil || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return envelope.Data
	}
	request(anonymous, "GET", "/capabilities", nil, 401, 3201)
	caps := request(owner, "GET", "/capabilities", nil, 200, 0)
	if caps["schema_version"] != float64(1) {
		t.Fatal(caps)
	}
	rows := json.RawMessage(`[{"kind":"turnHeader","rowId":1,"productTurnId":"share-product-turn-1","turnId":"share-turn-1","state":"completedSuccess","origin":"userInput","createdAt":1,"createdAtSeq":1,"startedAt":1}]`)
	digest := func(raw []byte) string {
		t.Helper()
		sum, err := contracts.ConversationShareDigest(raw)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	confirm := map[string]any{"selected_product_turn_ids": []string{"share-product-turn-1"}, "projection": map[string]any{"rows": rows}, "integrity": map[string]string{"projection_sha256": digest(rows), "artifact_set_sha256": digest([]byte("[]"))}, "disclosure_confirmation": map[string]any{"version": 1, "acknowledged_no_secret_detection": true, "accepted_at": 1}}
	raw, _ := json.Marshal(confirm)
	for _, mode := range []string{"private", "public_readonly", "public_importable"} {
		t.Run(mode, func(t *testing.T) {
			init := map[string]any{"schema_version": 1, "client_request_id": "publish-" + mode, "access_mode": mode, "title": "分享", "artifact_count": 0, "payload_sha256": digest(raw)}
			prep := request(owner, "POST", "/preparations", init, 200, 0)
			id := prep["preparation_id"].(string)
			if again := request(owner, "POST", "/preparations", init, 200, 0); again["preparation_id"] != id {
				t.Fatal(again)
			}
			init["title"] = "不同内容"
			request(owner, "POST", "/preparations", init, 409, 3001)
			init["title"] = "分享"
			path := "/preparations/" + id + "/confirm"
			request(other, "POST", path, confirm, 404, 3211)
			record := request(owner, "POST", path, confirm, 200, 0)
			code := record["share_code"].(string)
			if record["share_url"] != f.deps.Env.PublicShareOrigin+"/share/"+code {
				t.Fatal(record)
			}
			if retry := request(owner, "POST", path, confirm, 200, 0); retry["share_code"] != code {
				t.Fatal(retry)
			}
			if retry := request(owner, "POST", "/preparations", init, 200, 0); retry["status"] != "confirmed" {
				t.Fatal(retry)
			}
			continuation := map[string]any{"schema_version": 1, "client_request_id": "import"}
			for _, actor := range []teamAssetTestActor{anonymous, other, owner} {
				status, errCode := 200, 0
				if mode == "private" && actor != owner {
					if actor == anonymous {
						status, errCode = 401, 3213
					} else {
						status, errCode = 404, 3211
					}
				}
				result := request(actor, "GET", "/"+code+"/preview", nil, status, errCode)
				if status == 200 && (result["rows"] == nil || result["integrity"] == nil || result["artifacts"] == nil) {
					t.Fatal(result)
				}
				if mode == "public_readonly" {
					status, errCode = 403, 3214
				}
				grant := request(actor, "POST", "/"+code+"/continuation", continuation, status, errCode)
				if status == 200 {
					retry := request(actor, "POST", "/"+code+"/continuation", continuation, 200, 0)
					if grant["import_grant_id"] == nil || grant["import_grant_id"] != retry["import_grant_id"] {
						t.Fatal(grant, retry)
					}
				}
			}
			old := f.deps.Now
			f.deps.Now = func() time.Time { return time.UnixMilli(int64(record["expires_at"].(float64))) }
			request(owner, "GET", "/"+code+"/preview", nil, 410, 3212)
			if mode == "private" {
				request(other, "GET", "/"+code+"/preview", nil, 404, 3211)
			}
			f.deps.Now = old
		})
	}
}
func TestShareSiteCORS(t *testing.T) {
	f := newAPIEmptyFixture(t)
	f.deps.Env.PublicShareOrigin = "https://share.example.test"
	for _, path := range []string{"/api/v1/shares/test/preview", "/api/v1/platform/auth/init", "/api/v1/platform/auth/poll/test"} {
		for _, origin := range []string{f.deps.Env.PublicShareOrigin, "https://untrusted.test"} {
			r := httptest.NewRequest(http.MethodOptions, path, nil)
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			f.engine.ServeHTTP(w, r)
			if origin == f.deps.Env.PublicShareOrigin {
				if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != origin || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
					t.Fatal(fmt.Sprint(path, " ", w.Result()))
				}
			} else if w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal(w.Header())
			}
		}
	}
}
