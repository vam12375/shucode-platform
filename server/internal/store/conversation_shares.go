package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
)

type ConversationShare struct {
	ID            string
	OwnerID       string
	RequestID     string
	Title         string
	AccessMode    string
	PayloadSHA256 string
	Code          string
	ArtifactCount int
	CreatedAt     time.Time
	ExpiresAt     time.Time
	Rows          json.RawMessage
	Integrity     json.RawMessage
}

type ConversationShareStore interface {
	DeleteExpiredConversationShares(ctx context.Context, before time.Time) (int64, error)
	PrepareConversationShare(context.Context, ConversationShare) (*ConversationShare, error)
	GetConversationShare(ctx context.Context, id string) (*ConversationShare, error)
	GetPublishedConversationShare(ctx context.Context, code string) (*ConversationShare, error)
	// GetPublishedConversationShareMeta 只读取已发布分享的元数据（跳过 rows_json/integrity_json），用于附件鉴权与有效期校验。
	GetPublishedConversationShareMeta(ctx context.Context, code string) (*ConversationShare, error)
	ConfirmConversationShare(ctx context.Context, id, ownerID string, rows, integrity json.RawMessage, at time.Time) (*ConversationShare, error)
}

var (
	ErrConversationShareNotFound = errors.New("conversation share unavailable")
	ErrConversationShareConflict = errors.New("conversation share content conflict")
)

// Retries can serialize the same JSON with different spacing or key order.
func sameShareJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	left, err := contracts.ConversationShareDigest(a)
	if err != nil {
		return false
	}
	right, err := contracts.ConversationShareDigest(b)
	return err == nil && left == right
}

func canConfirmConversationShare(s *ConversationShare, ownerID string, rows, integrity json.RawMessage, at time.Time) error {
	if s == nil || s.OwnerID != ownerID || !at.Before(s.ExpiresAt) {
		return ErrConversationShareNotFound
	}
	if !json.Valid(rows) || !json.Valid(integrity) {
		return ErrConversationShareConflict
	}
	if s.Rows != nil && (!sameShareJSON(s.Rows, rows) || !sameShareJSON(s.Integrity, integrity)) {
		return ErrConversationShareConflict
	}
	return nil
}
