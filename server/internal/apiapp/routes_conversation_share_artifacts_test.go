package apiapp

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestConversationSharePrivateArtifactHTTP(t *testing.T) {
	f := newAPIEmptyFixture(t)
	owner := newTeamAssetTestActor(t, f, "Attachment owner")
	other := newTeamAssetTestActor(t, f, "Other reader")
	anonymous := teamAssetTestActor{}
	now := f.deps.Now()
	share := store.ConversationShare{ID: "prep1", OwnerID: owner.userID, RequestID: "req1", Title: "notes", Code: "code1", AccessMode: "private", ArtifactCount: 1, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if _, err := f.store.PrepareConversationShare(context.Background(), share); err != nil {
		t.Fatal(err)
	}
	data := []byte("<html>private notebook</html>")
	desc := shareTestDescriptor("file-1", "html", "html", "text/html", data)
	descriptor, _ := json.Marshal(desc)
	upload := func(actor teamAssetTestActor, bytesToUpload []byte) int {
		t.Helper()
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if err := w.WriteField("descriptor", string(descriptor)); err != nil {
			t.Fatal(err)
		}
		file, err := w.CreateFormFile("file", "report.html")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = file.Write(bytesToUpload); err != nil {
			t.Fatal(err)
		}
		w.Close()
		return teamAssetTestRequest(f, actor, "POST", "/api/v1/shares/preparations/prep1/artifacts", w.FormDataContentType(), &buf).Code
	}
	if got := upload(anonymous, data); got != 401 {
		t.Fatalf("anonymous upload: %d", got)
	}
	if got := upload(other, data); got != 404 {
		t.Fatalf("foreign upload: %d", got)
	}
	if got := upload(owner, []byte("wrong")); got != 422 {
		t.Fatalf("digest mismatch: %d", got)
	}
	if got := upload(owner, data); got != 200 {
		t.Fatalf("owner upload: %d", got)
	}
	digestJSON, _ := json.Marshal([]json.RawMessage{descriptor})
	digest, err := contracts.ConversationShareDigest(digestJSON)
	if err != nil {
		t.Fatal(err)
	}
	integrity, _ := json.Marshal(map[string]string{"artifact_set_sha256": digest})
	if _, err = f.store.ConfirmConversationShare(context.Background(), share.ID, owner.userID, json.RawMessage("[]"), integrity, now); err != nil {
		t.Fatal(err)
	}
	previewPath := "/api/v1/shares/code1/preview"
	if w := teamAssetTestRequest(f, other, "GET", previewPath, "", nil); w.Code != 404 || strings.Contains(w.Body.String(), "signature") {
		t.Fatalf("foreign access: %d", w.Code)
	}
	preview := teamAssetTestRequest(f, owner, "GET", previewPath, "", nil)
	var result struct {
		Data struct {
			Artifacts []struct {
				URL     string `json:"url"`
				Expires int64  `json:"url_expires_at"`
			}
		}
	}
	if err := json.Unmarshal(preview.Body.Bytes(), &result); err != nil || preview.Code != 200 || len(result.Data.Artifacts) != 1 {
		t.Fatalf("preview %d", preview.Code)
	}
	link := result.Data.Artifacts[0]
	u, err := url.Parse(link.URL)
	if err != nil || u.Scheme+"://"+u.Host != f.deps.Env.PublicAPIOrigin || strings.Contains(link.URL, owner.token) {
		t.Fatalf("download origin or credential")
	}
	r := teamAssetTestRequest(f, anonymous, "GET", u.RequestURI(), "", nil)
	if r.Code != 200 || r.Body.String() != string(data) || r.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(r.Header().Get("Content-Security-Policy"), "sandbox") || !strings.HasPrefix(r.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("delivery: %d %+v", r.Code, r.Header())
	}
	for _, modified := range []string{strings.Replace(u.RequestURI(), "code1", "code2", 1), strings.Replace(u.RequestURI(), "file-1", "file-2", 1), u.Path, u.RequestURI() + "0"} {
		if w := teamAssetTestRequest(f, anonymous, "GET", modified, "", nil); w.Code != 404 {
			t.Fatalf("accepted modified capability: %d", w.Code)
		}
	}
	f.deps.Now = func() time.Time { return time.UnixMilli(link.Expires) }
	if w := teamAssetTestRequest(f, anonymous, "GET", u.RequestURI(), "", nil); w.Code != 404 {
		t.Fatalf("expired capability: %d", w.Code)
	}
}
