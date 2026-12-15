package media

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func seedreamPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	src := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i] = byte(i / 4)
		src.Pix[i+1] = byte(i / 4 / width)
		src.Pix[i+3] = 255
	}
	// 左侧透明带，防止派生时把透明像素压成黑底。
	for y := range height {
		for x := range width / 8 {
			src.Pix[y*src.Stride+x*4+3] = 0
		}
	}
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSeedreamReferenceBeforeAdmission(t *testing.T) {
	for _, scenario := range []string{"ordered", "missing", "encoder-unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			m := seedream55FixtureModel()
			models, _ := json.Marshal([]Model{m})
			if err := f.s.Repo.Store.SetConfigValue(t.Context(), ConfigKey, models); err != nil {
				t.Fatal(err)
			}
			r := CanvasRequest{Kind: "image", ModelID: m.ID, Prompt: "test", Resolution: "2K", AspectRatio: "auto", Count: 1, BoardID: "b", NodeID: "n", WorkspacePath: "/fixture"}
			for i := range 2 {
				raw := pngBytes(t, 64+i, 64)
				if scenario == "encoder-unavailable" && i == 1 {
					raw = seedreamPNG(t, 768, 512)
				}
				a, err := f.s.UploadCanvasMedia(t.Context(), f.team, "wrong.jpg", "", bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				r.AssetIDs = append(r.AssetIDs, a.ID)
			}
			r.ExpectedQuoteMicro = seedream55Quote(m, r, 2)
			p, err := f.s.CreateCanvas(t.Context(), f.team, f.user, "", uuid.NewString(), r)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "missing" {
				if err = os.Remove(f.s.Blobs.Path(f.team, r.AssetIDs[1])); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "encoder-unavailable" {
				t.Setenv("PATH", t.TempDir())
			}
			f.s.Tick(t.Context())
			p = current(t, f, p)
			if scenario != "ordered" {
				want := "canvas_reference_asset_invalid"
				if scenario == "encoder-unavailable" {
					want = "reference_asset_not_ready"
				}
				if p.Status != "failed" || p.Error != want || p.Shots[0].ReservationID != "" || p.ChargedMicro != 0 || f.submits.Load() != 0 {
					t.Fatalf("preparation failure: %s / %s / %d", p.Status, p.Error, f.submits.Load())
				}
				return
			}
			if f.submits.Load() != 1 {
				t.Fatalf("reference submission count %d", f.submits.Load())
			}
			f.requestMu.Lock()
			defer f.requestMu.Unlock()
			images, ok := f.requestBodies[0]["image"].([]any)
			if !ok || len(images) != 2 {
				t.Fatal("reference count changed")
			}
			for i, item := range images {
				u, err := url.Parse(item.(string))
				if err != nil || u.Host != "media.example.test" || !strings.HasSuffix(u.Path, "/"+r.AssetIDs[i]+"/original.png") {
					t.Fatalf("reference %d: lost order, CDN origin or actual file format", i)
				}
			}
		})
	}
}

func TestSeedreamReferenceWindowAndFormat(t *testing.T) {
	b, team, a := previewFixture(t)
	start := time.Now().Truncate(5 * time.Minute)
	address := func(at time.Time) string { return b.signedSeedreamReference(team, a, "original.png", at) }
	if address(start) != address(start.Add(299*time.Second)) || address(start) == address(start.Add(5*time.Minute)) {
		t.Fatal("signature reuse must end at the next window")
	}
	for _, delta := range []time.Duration{-25 * time.Hour, 0, time.Hour} {
		u, _ := url.Parse(address(start.Add(delta)))
		q := u.Query()
		if b.VerifySeedreamReference(team, a.ID, "original.png", a.ID, q.Get("expires"), q.Get("signature")) != (delta == 0) {
			t.Fatal("signature lifetime mismatch")
		}
	}
	for mime, ext := range map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp", "image/gif": ".gif", "image/bmp": ".bmp", "image/tiff": ".tiff", "image/heic": ".heic", "image/heif": ".heif", "video/mp4": ""} {
		if seedreamImageExtension(mime) != ext {
			t.Fatalf("unexpected extension for %s", mime)
		}
	}
}

func TestSeedreamReferenceStillImageDimensions(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("requires ffprobe")
	}
	f := setup(t)
	for _, tc := range []struct {
		name, webp string
		valid      bool
	}{
		{"48x32", "UklGRkoAAABXRUJQVlA4ID4AAABQAwCdASowACAAPpFGnkslo6KhpWgAsBIJZwDQ+oAAK/fDcAD+7tPf/i3P266Q//4tDrQ60NEZSbyqgAAAAA==", true},
		{"12x32", "UklGRkQAAABXRUJQVlA4IDgAAAAQAwCdASoMACAAPpE4l0eloyIhMAgAsBIJQBai0AAQNgAA/u7T3/c3FufpQf/FodaHWho0GzyAAA==", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := base64.StdEncoding.DecodeString(tc.webp)
			if err != nil {
				t.Fatal(err)
			}
			a, err := f.s.UploadCanvasMedia(t.Context(), f.team, "static.webp", "", bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.validateSeedream55Asset(t.Context(), a, f.team, false); (err == nil) != tc.valid {
				t.Fatalf("static WebP validation: %v", err)
			}
		})
	}
}

func TestSeedreamReferenceVariant(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg with libwebp")
	}
	f := setup(t)
	b := f.s.Blobs
	source := seedreamPNG(t, 1024, 2560)
	a, err := f.s.UploadCanvasMedia(t.Context(), f.team, "original", "", bytes.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			raw, err := b.PrepareSeedreamReference(ctx, f.team, a, false)
			u, parseErr := url.Parse(raw)
			if err != nil || parseErr != nil || !strings.HasSuffix(u.Path, ".webp") {
				t.Errorf("no prepared WebP: %v", err)
			}
		})
	}
	wg.Wait()
	raw, err := b.PrepareSeedreamReference(ctx, f.team, a, false)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	path, mime, err := b.SeedreamReferenceFile(f.team, a, filepath.Base(u.Path), u.Query().Get("v"))
	if err != nil || mime != "image/webp" || path == b.Path(f.team, a.ID) {
		t.Fatalf("wrong variant %s %v", mime, err)
	}
	encoded, err := os.ReadFile(path)
	if err != nil || len(encoded) >= len(source) {
		t.Fatal("reference was not reduced")
	}
	output, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "rawvideo", "-pix_fmt", "rgba", "-frames:v", "1", "pipe:1").Output()
	if err != nil || len(output) != 1024*2560*4 || output[3] != 0 || output[4*400+3] != 255 {
		t.Fatalf("wrong aspect ratio or alpha: %d bytes, %v", len(output), err)
	}
	t.Logf("PNG %d bytes -> WebP %d bytes", len(source), len(encoded))
	stamp := time.Unix(1_700_000_000, 0)
	if err = os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err = b.PrepareSeedreamReference(ctx, f.team, a, false); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(stamp) {
		t.Fatal("re-encoded an existing variant")
	}
	layers, err := b.PrepareSeedreamReference(ctx, f.team, a, true)
	if err != nil || !strings.Contains(layers, "/original.png?") {
		t.Fatal("layer decomposition must use original pixels")
	}
	if original, err := os.ReadFile(b.Path(f.team, a.ID)); err != nil || !bytes.Equal(original, source) {
		t.Fatal("original was modified")
	}
	if err := os.WriteFile(path, encoded[:32], 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.SeedreamReferenceFile(f.team, a, filepath.Base(u.Path), u.Query().Get("v")); err == nil {
		t.Fatal("truncated reference served")
	}
	if _, err := b.PrepareSeedreamReference(ctx, f.team, a, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.Path(f.team, a.ID)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.SeedreamReferenceFile(f.team, a, filepath.Base(u.Path), u.Query().Get("v")); err == nil {
		t.Fatal("reference resurrected a missing source")
	}
}
