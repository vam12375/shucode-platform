package apiapp

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
)

func shareTestDescriptor(id, kind, extension, mime string, data []byte) map[string]any {
	return map[string]any{"artifact_id": id, "logical_artifact_key": "key", "producer_product_turn_id": "turn", "artifact_version": 1, "state": "current", "ref": "mendao-artifact://share/" + id, "artifact_type": kind, "display_name": "report." + extension, "extension": extension, "mime_type": mime, "size_bytes": len(data), "sha256": fmt.Sprintf("%x", sha256.Sum256(data))}
}
func TestConversationShareUploadValidation(t *testing.T) {
	content := []byte("# report")
	d := shareTestDescriptor("file-1", "md", "md", "text/markdown", content)
	for _, tc := range []struct {
		key   string
		value any
	}{{"size_bytes", 100}, {"sha256", fmt.Sprintf("%064d", 1)}, {"ref", "mendao-artifact://share/file-2"}, {"display_name", "../bad.md"}, {"mime_type", "application/pdf"}, {"extension", "docx"}, {"artifact_version", 0}, {"unknown", true}, {"size_bytes", nil}} {
		bad := map[string]any{}
		for k, v := range d {
			bad[k] = v
		}
		bad[tc.key] = tc.value
		raw, _ := json.Marshal(bad)
		if _, err := parseShareArtifact(raw, content); err == nil {
			t.Errorf("accepted %s=%v", tc.key, tc.value)
		}
	}
	for _, tc := range []struct {
		kind, ext, mime string
		data            []byte
		valid           bool
	}{
		{"md", "md", "text/markdown", content, true}, {"html", "html", "text/html", []byte("<article>note</article>"), true}, {"text", "txt", "text/plain", []byte{0xff}, false}, {"image", "png", "image/png", content, false}, {"pdf", "pdf", "application/pdf", content, false},
	} {
		raw, _ := json.Marshal(shareTestDescriptor("file", tc.kind, tc.ext, tc.mime, tc.data))
		if _, err := parseShareArtifact(raw, tc.data); (err == nil) != tc.valid {
			t.Errorf("format %s: %v", tc.kind, err)
		}
	}
	var b bytes.Buffer
	archive := zip.NewWriter(&b)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml"} {
		w, _ := archive.Create(name)
		w.Write([]byte("document"))
	}
	archive.Close()
	raw, _ := json.Marshal(shareTestDescriptor("file", "docx", "docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", b.Bytes()))
	if _, err := parseShareArtifact(raw, b.Bytes()); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(shareTestDescriptor("file", "xlsx", "xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", b.Bytes()))
	if _, err := parseShareArtifact(raw, b.Bytes()); err == nil {
		t.Fatal("accepted different Office format")
	}
}
