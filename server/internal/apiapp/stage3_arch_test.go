package apiapp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsoleAssetsStartupCacheAndETag304(t *testing.T) {
	f := newTenantFixture(t)
	installTestConsole(t, f.apiFixture)

	// 公开静态资源应携带内容哈希 ETag，并通过 If-None-Match 返回 304 零正文。
	first := f.do("GET", "/console/assets/public.js", "", "")
	if first.Code != http.StatusOK {
		t.Fatalf("public asset first GET: %d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag on public console asset, headers=%v", first.Header())
	}
	cached := f.doForge("GET", "/console/assets/public.js", "", "", map[string]string{"If-None-Match": etag})
	if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
		t.Fatalf("expected 304 with empty body for matching ETag, got %d len=%d", cached.Code, cached.Body.Len())
	}

	// index.html 同样带有 ETag，但保持 Cache-Control: no-store，支持条件校验返回 304。
	idx := f.do("GET", "/console/", "", "")
	if idx.Code != http.StatusOK || idx.Header().Get("ETag") == "" {
		t.Fatalf("index GET: code=%d etag=%q", idx.Code, idx.Header().Get("ETag"))
	}
	idx304 := f.doForge("GET", "/console/", "", "", map[string]string{"If-None-Match": idx.Header().Get("ETag")})
	if idx304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for index.html, got %d", idx304.Code)
	}

	// 私有静态资源仍需先鉴权，通过后返回 ETag（且保持 private, no-store）；未鉴权即使带 ETag 也返回 404。
	priv := f.do("GET", "/console/assets/platform.js", f.rootCookie, "")
	if priv.Code != http.StatusOK || priv.Header().Get("ETag") == "" {
		t.Fatalf("platform asset GET: code=%d etag=%q", priv.Code, priv.Header().Get("ETag"))
	}
	privAnon := f.doForge("GET", "/console/assets/platform.js", "", "", map[string]string{"If-None-Match": priv.Header().Get("ETag")})
	if privAnon.Code != http.StatusNotFound {
		t.Fatalf("unauthenticated ETag request must return 404, got %d", privAnon.Code)
	}
	priv304 := f.doForge("GET", "/console/assets/platform.js", f.rootCookie, "", map[string]string{"If-None-Match": priv.Header().Get("ETag")})
	if priv304.Code != http.StatusNotModified {
		t.Fatalf("authenticated matching ETag should return 304, got %d", priv304.Code)
	}
}

func TestParseStreamedMultipartWritesToPersistentSpoolWithSHA256(t *testing.T) {
	spoolRoot := t.TempDir()
	payload := bytes.Repeat([]byte("mendao-stream-upload-"), 4096)
	expectedSum := sha256.Sum256(payload)
	expectedHex := hex.EncodeToString(expectedSum[:])

	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	if err := writer.WriteField("product", "demo-sku"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "clip.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	form, err := parseStreamedMultipart(req, spoolRoot, int64(len(payload))+64, 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer form.RemoveAll()

	if got := form.Value("product"); got != "demo-sku" {
		t.Fatalf("product=%q want demo-sku", got)
	}
	uploaded := form.FirstFile("file")
	if uploaded == nil {
		t.Fatal("missing uploaded file")
	}
	if uploaded.SHA256 != expectedHex {
		t.Fatalf("sha256=%s want %s", uploaded.SHA256, expectedHex)
	}
	if uploaded.Size != int64(len(payload)) {
		t.Fatalf("size=%d want %d", uploaded.Size, len(payload))
	}
	expectedDir := filepath.Join(spoolRoot, ".uploads")
	if !strings.HasPrefix(uploaded.TempPath, expectedDir) {
		t.Fatalf("expected temp file inside persistent spool %s, got %s", expectedDir, uploaded.TempPath)
	}
	tempPath := uploaded.TempPath
	form.RemoveAll()
	if _, err := os.Stat(tempPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file to be removed, stat err=%v", err)
	}
}
