package apiapp

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSeedreamReferenceHTTP(t *testing.T) {
	for _, large := range []bool{false, true} {
		name, ext, mime := "original", ".jpg", "image/jpeg"
		if large {
			name, ext, mime = "derived", ".webp", "image/webp"
		}
		t.Run(name, func(t *testing.T) {
			f, _, team := newUserConfigPolicyFixture(t)
			s := f.deps.Media
			s.Blobs.Root = t.TempDir()
			s.Blobs.Origin = "https://cdn.example.test"
			var src bytes.Buffer
			if large {
				if _, err := exec.LookPath("ffmpeg"); err != nil {
					t.Skip("requires ffmpeg with libwebp")
				}
				encoder := png.Encoder{CompressionLevel: png.NoCompression}
				if err := encoder.Encode(&src, image.NewGray(image.Rect(0, 0, 1280, 1024))); err != nil {
					t.Fatal(err)
				}
			} else if err := jpeg.Encode(&src, image.NewGray(image.Rect(0, 0, 60, 60)), nil); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			a, err := s.UploadCanvasMedia(ctx, team, "unknown.gif", "", bytes.NewReader(src.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := s.Blobs.PrepareSeedreamReference(ctx, team, a, false)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(raw)
			if err != nil || u.Host != "cdn.example.test" || !strings.HasSuffix(u.Path, ext) {
				t.Fatal("provider reference format")
			}
			q := u.Query()
			expires, _ := strconv.ParseInt(q.Get("expires"), 10, 64)
			if ttl := expires - time.Now().Unix(); ttl > 86400 || ttl < 86100 {
				t.Fatalf("unexpected provider TTL %d", ttl)
			}
			request := func(method, uri, header, value string, status int) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(method, uri, nil)
				if header != "" {
					req.Header.Set(header, value)
				}
				rec := httptest.NewRecorder()
				f.engine.ServeHTTP(rec, req)
				if rec.Code != status {
					t.Fatalf("expected %d, got %d", status, rec.Code)
				}
				if status >= 400 {
					if rec.Header().Get("Cache-Control") != "no-store" {
						t.Fatal("error can be cached")
					}
				} else {
					assertSignedImageCache(t, rec, 300)
				}
				return rec
			}
			get := request("GET", u.RequestURI(), "", "", 200)
			if get.Header().Get("Content-Type") != mime || get.Header().Get("Location") != "" ||
				(large && get.Body.Len() >= src.Len()) || (!large && !bytes.Equal(get.Body.Bytes(), src.Bytes())) {
				t.Fatal("invalid provider response")
			}
			head := request("HEAD", u.RequestURI(), "", "", 200)
			if head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(get.Body.Len()) || head.Header().Get("Content-Type") != mime {
				t.Fatal("HEAD disagrees with GET")
			}
			part := request("GET", u.RequestURI(), "Range", "bytes=1-12", 206)
			if !bytes.Equal(part.Body.Bytes(), get.Body.Bytes()[1:13]) {
				t.Fatal("incorrect byte range")
			}
			request("GET", u.RequestURI(), "If-None-Match", get.Header().Get("ETag"), 304)
			request("GET", u.RequestURI(), "Range", "bytes=999999999-", 416)
			display, _ := url.Parse(a.URL)
			legacy, _ := url.Parse(s.Blobs.URL(team, a.ID))
			for _, bad := range []string{
				strings.Replace(u.RequestURI(), team, uuid.NewString(), 1),
				strings.Replace(u.RequestURI(), a.ID, uuid.NewString(), 1),
				strings.Replace(u.RequestURI(), ext, ".png", 1),
				strings.Replace(u.RequestURI(), q.Get("v"), "changed", 1),
				strings.Replace(u.RequestURI(), q.Get("expires"), "1", 1),
				u.RequestURI() + "&signature=other", u.RequestURI() + "&v=other",
				u.Path + "?" + display.RawQuery, u.Path + "?" + legacy.RawQuery + "&v=" + a.Checksum,
				legacy.Path + "?" + u.RawQuery,
				u.Path + "?expires=1&signature=invalid",
			} {
				request("GET", bad, "", "", 403)
			}
			for _, original := range []*url.URL{display, legacy} {
				if got := request("GET", original.RequestURI(), "", "", 200); !bytes.Equal(got.Body.Bytes(), src.Bytes()) {
					t.Fatal("original bytes changed")
				}
			}
			if large {
				path, _, err := s.Blobs.SeedreamReferenceFile(team, a, filepath.Base(u.Path), q.Get("v"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				request("HEAD", u.RequestURI(), "", "", 404)
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("HEAD started an encoder")
				}
			}
			if err := s.Repo.RemoveAsset(ctx, team, a.ID); err != nil {
				t.Fatal(err)
			}
			request("GET", u.RequestURI(), "", "", 404)
		})
	}
}
