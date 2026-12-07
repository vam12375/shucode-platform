package apiapp

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type shareArtifactFormat struct {
	Kind       string   `json:"type"`
	Extensions []string `json:"extensions"`
	MIME       []string `json:"mime_types"`
}

var shareFormats = []shareArtifactFormat{
	{"image", []string{"png", "jpg", "jpeg", "webp", "gif"}, []string{"image/png", "image/jpeg", "image/webp", "image/gif"}},
	{"pdf", []string{"pdf"}, []string{"application/pdf"}},
	{"pptx", []string{"pptx"}, []string{"application/vnd.openxmlformats-officedocument.presentationml.presentation"}},
	{"docx", []string{"docx"}, []string{"application/vnd.openxmlformats-officedocument.wordprocessingml.document"}},
	{"xlsx", []string{"xlsx"}, []string{"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"}},
	{"md", []string{"md"}, []string{"text/markdown"}},
	{"text", []string{"txt"}, []string{"text/plain"}},
	{"html", []string{"htm", "html"}, []string{"text/html"}},
}

func shareArtifactCapabilities() gin.H {
	return gin.H{"allowed_artifacts": shareFormats, "max_artifact_count": store.ConversationShareMaxArtifactCount, "max_artifact_bytes": store.ConversationShareMaxArtifactBytes, "max_total_artifact_bytes": store.ConversationShareMaxTotalArtifactBytes}
}

var (
	shareArtifactSafeID       = regexp.MustCompile(`^[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,255}$`)
	errShareArtifactFormat    = errors.New("artifact type or content is not allowed")
	errShareArtifactIntegrity = errors.New("artifact content does not match descriptor")
)

type shareArtifactUploadDescriptor struct {
	ID           string  `json:"artifact_id"`
	LogicalKey   string  `json:"logical_artifact_key"`
	TurnID       string  `json:"producer_product_turn_id"`
	Version      int     `json:"artifact_version"`
	State        string  `json:"state"`
	Ref          string  `json:"ref"`
	Kind         string  `json:"artifact_type"`
	Name         string  `json:"display_name"`
	OriginalPath *string `json:"original_path,omitempty"`
	Extension    string  `json:"extension"`
	MIME         string  `json:"mime_type"`
	Size         *int    `json:"size_bytes"`
	Hash         string  `json:"sha256"`
}

func parseShareArtifact(raw json.RawMessage, data []byte) (*shareArtifactUploadDescriptor, error) {
	if len(raw) == 0 || len(raw) > 64<<10 {
		return nil, errShareArtifactFormat
	}
	// This decoder also detects duplicate members and invalid Unicode before storage.
	if _, err := contracts.ConversationShareDigest(raw); err != nil {
		return nil, errShareArtifactFormat
	}
	var d shareArtifactUploadDescriptor
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, errShareArtifactFormat
	}
	if !shareArtifactSafeID.MatchString(d.ID) || d.Ref != "mendao-artifact://share/"+d.ID || strings.TrimSpace(d.LogicalKey) == "" || strings.TrimSpace(d.TurnID) == "" || d.Version <= 0 || d.State != "current" || d.Size == nil ||
		strings.TrimSpace(d.Name) == "" || len(d.Name) > 1024 || strings.ContainsAny(d.Name, "/\\") || strings.IndexFunc(d.Name, unicode.IsControl) >= 0 ||
		!strings.EqualFold(path.Ext(d.Name), "."+d.Extension) || (d.OriginalPath != nil && strings.TrimSpace(*d.OriginalPath) == "") {
		return nil, errShareArtifactFormat
	}
	// The wire schema is exact. Go struct decoding alone accepts differently cased keys and optional nulls.
	normalized, _ := json.Marshal(d)
	var received, canonical map[string]json.RawMessage
	if json.Unmarshal(raw, &received) != nil || json.Unmarshal(normalized, &canonical) != nil || len(received) != len(canonical) {
		return nil, errShareArtifactFormat
	}
	for k := range received {
		if _, ok := canonical[k]; !ok {
			return nil, errShareArtifactFormat
		}
	}
	digest := sha256.Sum256(data)
	if *d.Size != len(data) || hex.EncodeToString(digest[:]) != d.Hash {
		return nil, errShareArtifactIntegrity
	}
	for _, f := range shareFormats {
		if d.Kind == f.Kind && slices.Contains(f.Extensions, d.Extension) && slices.Contains(f.MIME, d.MIME) && shareArtifactContentMatches(d, data) {
			return &d, nil
		}
	}
	return nil, errShareArtifactFormat
}
func shareArtifactContentMatches(d shareArtifactUploadDescriptor, data []byte) bool {
	switch d.Kind {
	case "text", "md", "html":
		return utf8.Valid(data) && !bytes.ContainsRune(data, '\x00')
	case "image":
		expected := map[string]string{"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "webp": "image/webp", "gif": "image/gif"}[d.Extension]
		return d.MIME == expected && http.DetectContentType(data) == expected
	case "pdf":
		return http.DetectContentType(data) == "application/pdf"
	default:
		mainPart := map[string]string{"docx": "word/document.xml", "xlsx": "xl/workbook.xml", "pptx": "ppt/presentation.xml"}[d.Kind]
		archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return false
		}
		hasManifest, hasMain := false, false
		for _, f := range archive.File {
			if f.Name == "[Content_Types].xml" {
				hasManifest = true
			}
			if f.Name == mainPart && f.UncompressedSize64 > 0 {
				hasMain = true
			}
		}
		return hasManifest && hasMain
	}
}
