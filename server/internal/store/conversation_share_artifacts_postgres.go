package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *PostgresStore) PutConversationShareArtifact(ctx context.Context, shareID, ownerID string, artifact ConversationShareArtifact, at time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	share, err := scanConversationShare(tx.QueryRow(ctx, `SELECT `+conversationShareColumns+` FROM conversation_shares WHERE id=$1 FOR UPDATE`, shareID))
	if err != nil {
		return err
	}
	if err = checkShareArtifactOwner(share, ownerID, at); err != nil {
		return err
	}
	var existing json.RawMessage
	var count, total int
	err = tx.QueryRow(ctx, `SELECT (SELECT descriptor FROM conversation_share_artifacts WHERE share_id=$1 AND artifact_id=$2), COUNT(*), COALESCE(SUM(octet_length(content)),0) FROM conversation_share_artifacts WHERE share_id=$1`, shareID, artifact.ID).Scan(&existing, &count, &total)
	if err != nil {
		return err
	}
	insert, err := checkShareArtifactAdmission(share, artifact, existing, count, total)
	if !insert {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO conversation_share_artifacts (share_id, artifact_id, descriptor, content) VALUES ($1,$2,$3,$4)`, shareID, artifact.ID, artifact.Descriptor, artifact.Data)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type shareArtifactQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func postgresShareArtifactDescriptors(ctx context.Context, q shareArtifactQuerier, shareID string) ([]ConversationShareArtifact, error) {
	rows, err := q.Query(ctx, `SELECT artifact_id,descriptor FROM conversation_share_artifacts WHERE share_id=$1 ORDER BY artifact_id`, shareID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []ConversationShareArtifact{}
	for rows.Next() {
		var a ConversationShareArtifact
		if err := rows.Scan(&a.ID, &a.Descriptor); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}
func (s *PostgresStore) ListConversationShareArtifactDescriptors(ctx context.Context, shareID string) ([]ConversationShareArtifact, error) {
	return postgresShareArtifactDescriptors(ctx, s.pool, shareID)
}
func (s *PostgresStore) GetConversationShareArtifact(ctx context.Context, shareID, id string) (*ConversationShareArtifact, error) {
	a := ConversationShareArtifact{ID: id}
	err := s.pool.QueryRow(ctx, `SELECT descriptor,content FROM conversation_share_artifacts WHERE share_id=$1 AND artifact_id=$2`, shareID, id).Scan(&a.Descriptor, &a.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}
func validatePostgresConversationShareArtifacts(ctx context.Context, tx pgx.Tx, share ConversationShare, integrity json.RawMessage) error {
	records, err := postgresShareArtifactDescriptors(ctx, tx, share.ID)
	if err != nil {
		return err
	}
	return checkConversationShareArtifactDigest(share, records, integrity)
}
