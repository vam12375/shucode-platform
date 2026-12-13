package contracts

import (
	"github.com/google/uuid"
	"math"
	"regexp"
)

type CanvasLocalAck struct {
	SourceAssetID string `json:"sourceAssetId"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
}

var deliveryDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func CanvasLocalAcks(body map[string]any) ([]CanvasLocalAck, bool) {
	items, ok := body["outputs"].([]any)
	if !ok || len(body) != 1 || len(items) == 0 || len(items) > 400 {
		return nil, false
	}
	out := make([]CanvasLocalAck, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok || len(row) != 3 {
			return nil, false
		}
		id, _ := row["sourceAssetId"].(string)
		size, _ := row["size"].(float64)
		digest, _ := row["sha256"].(string)
		if len(id) != 36 || uuid.Validate(id) != nil || seen[id] || size < 1 || size > 9007199254740991 || math.Trunc(size) != size || !deliveryDigest.MatchString(digest) {
			return nil, false
		}
		out = append(out, CanvasLocalAck{id, int64(size), digest})
		seen[id] = true
	}
	return out, true
}
