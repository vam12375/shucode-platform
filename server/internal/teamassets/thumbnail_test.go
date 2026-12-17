package teamassets

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func TestReadThumbnailCacheValidatesHeaderAndEOIWithoutFullDecode(t *testing.T) {
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	img.Set(1, 1, color.White)
	var valid bytes.Buffer
	if err := jpeg.Encode(&valid, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	goodPath := filepath.Join(dir, "good.jpg")
	if err := writeThumbnailCache(goodPath, valid.Bytes()); err != nil {
		t.Fatal(err)
	}
	got, ok := readThumbnailCache(goodPath)
	if !ok || !bytes.Equal(got, valid.Bytes()) {
		t.Fatalf("expected cache hit for valid JPEG, ok=%v len=%d", ok, len(got))
	}

	// 截断（缺少 EOI 尾标 0xFF 0xD9）的缓存文件必须被判无效并回退重建。
	truncatedPath := filepath.Join(dir, "truncated.jpg")
	if err := os.WriteFile(truncatedPath, valid.Bytes()[:len(valid.Bytes())-2], 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readThumbnailCache(truncatedPath); ok {
		t.Fatal("truncated JPEG cache without EOI should be rejected")
	}
}
