package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const conversationShareColumns = `id, owner_id::text, request_id, title, access_mode, payload_sha256, artifact_count, code, created_at, expires_at, rows_json, integrity_json`
const conversationShareMetaColumns = `id, owner_id::text, request_id, title, access_mode, payload_sha256, artifact_count, code, created_at, expires_at, NULL::jsonb, NULL::jsonb`

func scanConversationShare(row pgx.Row) (*ConversationShare, error) {
	var share ConversationShare
	err := row.Scan(&share.ID, &share.OwnerID, &share.RequestID, &share.Title, &share.AccessMode, &share.PayloadSHA256, &share.ArtifactCount, &share.Code, &share.CreatedAt, &share.ExpiresAt, &share.Rows, &share.Integrity)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &share, nil
}

func (s *PostgresStore) PrepareConversationShare(ctx context.Context, input ConversationShare) (*ConversationShare, error) {
	inserted, err := scanConversationShare(s.pool.QueryRow(ctx, `
        INSERT INTO conversation_shares (id,owner_id,request_id,title,access_mode,payload_sha256,artifact_count,code,created_at,expires_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
        ON CONFLICT (owner_id,request_id) DO NOTHING RETURNING `+conversationShareColumns,
		input.ID, input.OwnerID, input.RequestID, input.Title, input.AccessMode, input.PayloadSHA256, input.ArtifactCount, input.Code, input.CreatedAt, input.ExpiresAt))
	if uniqueViolation(err) {
		return nil, ErrConversationShareConflict
	}
	if inserted != nil || err != nil {
		return inserted, err
	}
	// A concurrent insert that won the unique key is visible to this new statement.
	return scanConversationShare(s.pool.QueryRow(ctx, `SELECT `+conversationShareColumns+` FROM conversation_shares WHERE owner_id=$1 AND request_id=$2`, input.OwnerID, input.RequestID))
}

func (s *PostgresStore) GetConversationShare(ctx context.Context, id string) (*ConversationShare, error) {
	return scanConversationShare(s.pool.QueryRow(ctx, `SELECT `+conversationShareColumns+` FROM conversation_shares WHERE id=$1`, id))
}

func (s *PostgresStore) GetPublishedConversationShare(ctx context.Context, code string) (*ConversationShare, error) {
	return scanConversationShare(s.pool.QueryRow(ctx, `SELECT `+conversationShareColumns+` FROM conversation_shares WHERE code=$1 AND rows_json IS NOT NULL`, code))
}

func (s *PostgresStore) GetPublishedConversationShareMeta(ctx context.Context, code string) (*ConversationShare, error) {
	return scanConversationShare(s.pool.QueryRow(ctx, `SELECT `+conversationShareMetaColumns+` FROM conversation_shares WHERE code=$1 AND rows_json IS NOT NULL`, code))
}

func (s *PostgresStore) ConfirmConversationShare(ctx context.Context, id, ownerID string, rows, integrity json.RawMessage, at time.Time) (*ConversationShare, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	share, err := scanConversationShare(tx.QueryRow(ctx, `SELECT `+conversationShareColumns+` FROM conversation_shares WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return nil, err
	}
	if err := canConfirmConversationShare(share, ownerID, rows, integrity, at); err != nil {
		return nil, err
	}
	if share.Rows != nil {
		return share, nil
	}

	// Attachment insertions lock this same preparation before accepting content.
	if err := validatePostgresConversationShareArtifacts(ctx, tx, *share, integrity); err != nil {
		return nil, err
	}
	published, err := scanConversationShare(tx.QueryRow(ctx, `UPDATE conversation_shares SET rows_json=$2,integrity_json=$3 WHERE id=$1 RETURNING `+conversationShareColumns, id, rows, integrity))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return published, nil
}

func (s *PostgresStore) DeleteExpiredConversationShares(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.pool.Exec(ctx, `DELETE FROM conversation_shares WHERE expires_at <= $1`, before)
	return result.RowsAffected(), err
}
