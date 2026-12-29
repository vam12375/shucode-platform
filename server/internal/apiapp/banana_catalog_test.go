package apiapp

import (
	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBananaCatalogModesAndCompatibility(t *testing.T) {
	var models []media.Model
	for _, task := range []string{"", "layer", "svg_layering", "upscale"} {
		models = append(models, media.Model{ID: "i" + task, Name: "Banana " + task, DisplayName: strings.TrimSpace("Banana " + task), Kind: "image", Adapter: "toapis", ProviderID: "fixture", UpstreamModel: "gemini-nano-banana-3", ImageTask: task, Resolutions: []string{"2K"}, PriceMicro: 1, PriceVersion: "v1"})
	}
	if err := media.ValidateModels(models); err != nil {
		t.Fatal(err)
	}
	seen := map[any]bool{}
	for i, item := range publicMediaModels(models) {
		if seen[item["groupId"]] || item["maxReferenceImages"] != 14 || item["nanoBananaTask"] != models[i].NanoBananaTask() || item["costMicro"] != nil || item["upstreamModel"] != nil {
			t.Fatalf("catalog %+v", item)
		}
		seen[item["groupId"]] = true
	}
	p := media.Project{Models: models, Canvas: &media.CanvasRequest{ModelID: "i", AspectRatio: "16:9"}}
	if !legacyBananaCanvas(p) {
		t.Fatal("ordinary hidden")
	}
	p.Canvas.AspectRatio = "8:1"
	if legacyBananaCanvas(p) {
		t.Fatal("unsupported ratio in legacy history")
	}
	p.Canvas.AspectRatio = "auto"
	p.Canvas.ModelID = "isvg_layering"
	if legacyBananaCanvas(p) {
		t.Fatal("svg in legacy history")
	}
}

func TestBananaSVGIsAnAttachment(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if !setSignedMediaHeaders(c, "image/svg+xml", "fixture", strconv.FormatInt(time.Now().Unix()+60, 10)) || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal(w.Header())
	}
}
