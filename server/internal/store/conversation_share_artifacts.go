package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

const (
	ConversationShareMaxArtifactCount      = 20
	ConversationShareMaxArtifactBytes      = 50 << 20
	ConversationShareMaxTotalArtifactBytes = 200 << 20
)

var ErrConversationShareArtifactSize = errors.New("conversation share attachment exceeds size limit")

type ConversationShareArtifact struct {
	ID         string
	Descriptor json.RawMessage
	Data       []byte
}
type ConversationShareArtifactStore interface {
	PutConversationShareArtifact(ctx context.Context, shareID, ownerID string, artifact ConversationShareArtifact, at time.Time) error
	ListConversationShareArtifactDescriptors(ctx context.Context, shareID string) ([]ConversationShareArtifact, error)
	GetConversationShareArtifact(ctx context.Context, shareID, id string) (*ConversationShareArtifact, error)
}

func checkShareArtifactOwner(share *ConversationShare, ownerID string, at time.Time) error {
	if share == nil || share.OwnerID != ownerID || !at.Before(share.ExpiresAt) {
		return ErrConversationShareNotFound
	}
	if share.Rows != nil {
		return ErrConversationShareConflict
	}
	return nil
}
func checkShareArtifactAdmission(share *ConversationShare, artifact ConversationShareArtifact, existing json.RawMessage, count, total int) (bool, error) {
	if existing != nil {
		if sameShareJSON(existing, artifact.Descriptor) {
			return false, nil
		}
		return false, ErrConversationShareConflict
	}
	if count >= share.ArtifactCount || count >= ConversationShareMaxArtifactCount {
		return false, ErrConversationShareConflict
	}
	if len(artifact.Data) > ConversationShareMaxArtifactBytes || total+len(artifact.Data) > ConversationShareMaxTotalArtifactBytes {
		return false, ErrConversationShareArtifactSize
	}
	return true, nil
}

func checkConversationShareArtifactDigest(share ConversationShare, records []ConversationShareArtifact, integrity json.RawMessage) error {
	if share.ArtifactCount != len(records) {
		return ErrConversationShareConflict
	}
	// The client sorts public artifact IDs with String.localeCompare before hashing.
	collation := collate.New(language.English)
	sort.Slice(records, func(i, j int) bool { return collation.CompareString(records[i].ID, records[j].ID) < 0 })
	descriptors := make([]json.RawMessage, 0, len(records))
	for _, a := range records {
		descriptors = append(descriptors, a.Descriptor)
	}
	raw, err := json.Marshal(descriptors)
	if err != nil {
		return err
	}
	digest, err := contracts.ConversationShareDigest(raw)
	if err != nil {
		return err
	}
	var expected struct {
		ArtifactSet string `json:"artifact_set_sha256"`
	}
	if json.Unmarshal(integrity, &expected) != nil || digest != expected.ArtifactSet {
		return ErrConversationShareConflict
	}
	return nil
}
