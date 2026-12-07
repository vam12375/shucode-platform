package contracts

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

type SharePreparation struct {
	RequestID     string `json:"client_request_id"`
	Title         string `json:"title"`
	Version       int    `json:"schema_version"`
	Mode          string `json:"access_mode"`
	PayloadSHA256 string `json:"payload_sha256"`
	ArtifactCount *int   `json:"artifact_count"`
}
type ShareConfirmation struct {
	Turns      []string `json:"selected_product_turn_ids"`
	Projection struct {
		Rows json.RawMessage `json:"rows"`
	} `json:"projection"`
	Integrity struct {
		Projection string `json:"projection_sha256"`
		Artifacts  string `json:"artifact_set_sha256"`
	} `json:"integrity"`
	Disclosure struct {
		Version      int    `json:"version"`
		AcceptedAt   *int64 `json:"accepted_at"`
		Acknowledged bool   `json:"acknowledged_no_secret_detection"`
	} `json:"disclosure_confirmation"`
}
type ShareContinuation struct {
	RequestID string `json:"client_request_id"`
	Version   int    `json:"schema_version"`
}

var shareDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (r SharePreparation) Valid() bool {
	return r.Version == 1 && strings.TrimSpace(r.RequestID) != "" && strings.TrimSpace(r.Title) != "" && r.ArtifactCount != nil && *r.ArtifactCount >= 0 && shareDigestPattern.MatchString(r.PayloadSHA256) && (r.Mode == "private" || r.Mode == "public_readonly" || r.Mode == "public_importable")
}

var publicProductTurn = regexp.MustCompile(`^share-product-turn-[1-9][0-9]*$`)
var publicTurn = regexp.MustCompile(`^share-turn-[1-9][0-9]*$`)

func (r ShareConfirmation) Validate(maxRows int) int {
	if !r.Disclosure.Acknowledged || r.Disclosure.Version != 1 || r.Disclosure.AcceptedAt == nil || *r.Disclosure.AcceptedAt < 0 {
		return 3206
	}
	if !shareDigestPattern.MatchString(r.Integrity.Artifacts) {
		return 3001
	}
	digest, err := ConversationShareDigest(r.Projection.Rows)
	if err != nil || digest != r.Integrity.Projection {
		return 3205
	}
	turns := map[string]int{}
	for _, turn := range r.Turns {
		if _, ok := turns[turn]; ok || !publicProductTurn.MatchString(turn) {
			return 3205
		}
		turns[turn] = 0
	}
	var rows []map[string]any
	if len(turns) == 0 || json.Unmarshal(r.Projection.Rows, &rows) != nil || len(rows) == 0 {
		return 3205
	}
	if len(rows) > maxRows {
		return 3209
	}
	for i, row := range rows {
		turn, _ := row["productTurnId"].(string)
		id, _ := row["turnId"].(string)
		if _, ok := turns[turn]; !ok || !publicTurn.MatchString(id) || row["rowId"] != float64(i+1) {
			return 3205
		}
		if !safeShareRow(row) {
			return 3207
		}
		if row["kind"] == "turnHeader" {
			turns[turn]++
		}
	}
	for _, headers := range turns {
		if headers != 1 {
			return 3205
		}
	}
	return 0
}

// Only persist fields produced by the v1 public projection. This excludes workspace IDs,
// local tool handles, write actions and raw subagent transcripts even on direct API calls.
var shareRowFields = map[string]string{
	"turnHeader":     "origin executionKind state startedAt endedAt activeMs workSegments fileChanges",
	"userInput":      "text origin originMeta guided attachments",
	"assistantText":  "text state model",
	"reasoning":      "text state durationMs",
	"toolCall":       "toolCallId toolName status inputText input output display error backgrounded startedAt endedAt",
	"artifact":       "artifactVersionId logicalArtifactKey displayName artifactType mimeType sizeBytes sha256 ref state",
	"timelineMarker": "lane marker",
}

func safeShareRow(row map[string]any) bool {
	kind, _ := row["kind"].(string)
	fields, ok := shareRowFields[kind]
	if !ok {
		return false
	}
	allowed := " kind rowId turnId entityId productTurnId visibility createdAt createdAtSeq " + fields + " "
	for key := range row {
		if key == "" || strings.ContainsAny(key, " \t\n\r") || !strings.Contains(allowed, " "+key+" ") {
			return false
		}
	}
	if _, ok := row["createdAt"].(float64); !ok {
		return false
	}
	if _, ok := row["createdAtSeq"].(float64); !ok {
		return false
	}
	switch kind {
	case "turnHeader":
		if row["state"] != "completedSuccess" && row["state"] != "completedInterrupted" && row["state"] != "failed" {
			return false
		}
	case "assistantText", "reasoning", "userInput":
		if _, ok := row["text"].(string); !ok || row["state"] == "streaming" {
			return false
		}
	case "artifact":
		id, ok := row["artifactVersionId"].(string)
		if !ok || row["ref"] != "mendao-artifact://share/"+id {
			return false
		}
	case "toolCall":
		display, _ := row["display"].(map[string]any)
		if display["kind"] == "node_repl_images" {
			return false
		}
	}
	return safeShareValue(row)
}
func safeShareValue(value any) bool {
	switch v := value.(type) {
	case string:
		s := strings.ToLower(v)
		return !strings.HasPrefix(s, "file:") && !strings.HasPrefix(s, "data:") && (!strings.HasPrefix(s, "mendao-artifact:") || strings.HasPrefix(v, "mendao-artifact://share/"))
	case []any:
		for _, e := range v {
			if !safeShareValue(e) {
				return false
			}
		}
	case map[string]any:
		for _, e := range v {
			if !safeShareValue(e) {
				return false
			}
		}
	}
	return true
}

// DecodeShareRequest rejects unknown fields and ambiguous JSON before hashing or storage.
func DecodeShareRequest(raw json.RawMessage, dst any) bool {
	if _, err := ConversationShareDigest(raw); err != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil
}
