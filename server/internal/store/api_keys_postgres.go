package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func validNewAPIKey(record APIKeyRecord) bool {
	return canonicalUUID(record.ID) && canonicalUUID(record.UserID) && canonicalUUID(record.BillingAccountID) &&
		strings.TrimSpace(record.Name) != "" && record.TokenHash != "" && record.TokenHint != "" &&
		!record.CreatedAt.IsZero() && (record.ExpiresAt == nil || record.ExpiresAt.After(record.CreatedAt)) &&
		record.RevokedAt == nil && record.LastUsedAt == nil && validAPIKeyLimits(record.APIKeyLimits)
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func (s *PostgresStore) CreateAPIKey(ctx context.Context, record APIKeyRecord) error {
	if !validNewAPIKey(record) {
		return ErrInvalidInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	active, err := lockAPIKeyOwner(ctx, tx, record.UserID)
	if err != nil {
		return err
	}
	if !active {
		return ErrPersonalAccountForbidden
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO personal_api_keys(id, user_id, billing_account_id, name, token_hash, token_hint, created_at, expires_at,
			quota_micro, window_5h_micro, window_1d_micro, window_7d_micro, concurrency_limit, ip_allowlist, ip_blocklist, allowed_models)
		SELECT $1::uuid, a.user_id, a.team_id, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16
		FROM personal_accounts a JOIN teams t ON t.id = a.team_id
		WHERE a.user_id = $2::uuid AND a.team_id = $3::uuid AND t.disabled_at IS NULL`,
		record.ID, record.UserID, record.BillingAccountID, record.Name, record.TokenHash, record.TokenHint,
		record.CreatedAt, record.ExpiresAt,
		record.QuotaMicro, record.Window5hMicro, record.Window1dMicro, record.Window7dMicro, record.ConcurrencyLimit,
		nonNilStrings(record.IPAllowlist), nonNilStrings(record.IPBlocklist), nonNilStrings(record.AllowedModels))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrInvalidInput
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrPersonalAccountForbidden
	}
	return tx.Commit(ctx)
}

const apiKeyMetadataCols = `k.id::text, k.user_id::text, k.billing_account_id::text, k.name, k.token_hint, k.created_at, k.expires_at, k.revoked_at, k.last_used_at,
	k.quota_micro, k.window_5h_micro, k.window_1d_micro, k.window_7d_micro, k.concurrency_limit::bigint, k.ip_allowlist, k.ip_blocklist, k.allowed_models`

func apiKeyMetadataDest(record *APIKeyRecord) []any {
	return []any{&record.ID, &record.UserID, &record.BillingAccountID, &record.Name, &record.TokenHint,
		&record.CreatedAt, &record.ExpiresAt, &record.RevokedAt, &record.LastUsedAt,
		&record.QuotaMicro, &record.Window5hMicro, &record.Window1dMicro, &record.Window7dMicro, &record.ConcurrencyLimit,
		&record.IPAllowlist, &record.IPBlocklist, &record.AllowedModels}
}

// UpdateAPIKeyLimits 覆盖密钥的全部限制字段；已吊销密钥不再可编辑。
func (s *PostgresStore) UpdateAPIKeyLimits(ctx context.Context, userID, keyID string, limits APIKeyLimits) (bool, error) {
	if !canonicalUUID(userID) || !canonicalUUID(keyID) || !validAPIKeyLimits(limits) {
		return false, ErrInvalidInput
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE personal_api_keys SET quota_micro = $3, window_5h_micro = $4, window_1d_micro = $5, window_7d_micro = $6,
			concurrency_limit = $7, ip_allowlist = $8, ip_blocklist = $9, allowed_models = $10
		WHERE user_id = $1::uuid AND id = $2::uuid AND revoked_at IS NULL`,
		userID, keyID, limits.QuotaMicro, limits.Window5hMicro, limits.Window1dMicro, limits.Window7dMicro,
		limits.ConcurrencyLimit, nonNilStrings(limits.IPAllowlist), nonNilStrings(limits.IPBlocklist), nonNilStrings(limits.AllowedModels))
	return tag.RowsAffected() != 0, err
}

// apiKeyLimitDecision 在准入事务内按已结算用量判断密钥额度与滑动窗口，不预留、不冻结。
// 与团队准入同口径：已用 >= 上限即拒绝；窗口按准入时刻向前回溯。
func apiKeyLimitDecision(ctx context.Context, tx pgx.Tx, key *APIKeyRecord, now time.Time) (ReserveResult, error) {
	if key.QuotaMicro == nil && key.Window5hMicro == nil && key.Window1dMicro == nil && key.Window7dMicro == nil {
		return ReserveReserved, nil
	}
	var total, w5h, w1d, w7d int64
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(sum(credits_micro), 0)::bigint,
			COALESCE(sum(credits_micro) FILTER (WHERE created_at >= $2), 0)::bigint,
			COALESCE(sum(credits_micro) FILTER (WHERE created_at >= $3), 0)::bigint,
			COALESCE(sum(credits_micro) FILTER (WHERE created_at >= $4), 0)::bigint
		FROM usage_records
		WHERE api_key_id = $1::uuid AND ($5::boolean OR created_at >= $4)`,
		key.ID, now.Add(-5*time.Hour), now.Add(-24*time.Hour), now.Add(-7*24*time.Hour), key.QuotaMicro != nil).
		Scan(&total, &w5h, &w1d, &w7d)
	if err != nil {
		return "", err
	}
	return apiKeyLimitVerdict(key, total, w5h, w1d, w7d), nil
}

func (s *PostgresStore) SumAPIKeyUsage(ctx context.Context, keyID string, now time.Time) (APIKeyUsageTotals, error) {
	var out APIKeyUsageTotals
	if !canonicalUUID(keyID) {
		return out, nil
	}
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(credits_micro), 0)::bigint,
			COALESCE(sum(credits_micro) FILTER (WHERE created_at >= $2), 0)::bigint,
			COALESCE(sum(credits_micro) FILTER (WHERE created_at >= $3), 0)::bigint,
			COALESCE(sum(credits_micro) FILTER (WHERE created_at >= $4), 0)::bigint
		FROM usage_records WHERE api_key_id = $1::uuid`,
		keyID, now.Add(-5*time.Hour), now.Add(-24*time.Hour), now.Add(-7*24*time.Hour)).
		Scan(&out.TotalMicro, &out.Window5hMicro, &out.Window1dMicro, &out.Window7dMicro)
	return out, err
}

func apiKeyLimitVerdict(key *APIKeyRecord, total, w5h, w1d, w7d int64) ReserveResult {
	if key.QuotaMicro != nil && total >= *key.QuotaMicro {
		return ReserveDeniedKeyQuota
	}
	for _, w := range []struct {
		limit *int64
		used  int64
	}{{key.Window5hMicro, w5h}, {key.Window1dMicro, w1d}, {key.Window7dMicro, w7d}} {
		if w.limit != nil && w.used >= *w.limit {
			return ReserveDeniedKeyWindow
		}
	}
	return ReserveReserved
}

func (s *PostgresStore) FindAPIKeyByHash(ctx context.Context, hash string) (*APIKeyRecord, error) {
	var record APIKeyRecord
	err := s.pool.QueryRow(ctx, `SELECT `+apiKeyMetadataCols+` FROM personal_api_keys k WHERE k.token_hash = $1`, hash).
		Scan(apiKeyMetadataDest(&record)...)
	if queryErrNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	record.TokenHash = hash
	return &record, nil
}

func (s *PostgresStore) FindAPIKeyForUser(ctx context.Context, userID, keyID string) (*APIKeyRecord, error) {
	if !canonicalUUID(userID) || !canonicalUUID(keyID) {
		return nil, nil
	}
	var record APIKeyRecord
	err := s.pool.QueryRow(ctx, `SELECT `+apiKeyMetadataCols+` FROM personal_api_keys k WHERE k.user_id = $1::uuid AND k.id = $2::uuid`, userID, keyID).
		Scan(apiKeyMetadataDest(&record)...)
	if queryErrNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (s *PostgresStore) ListAPIKeys(ctx context.Context, userID string) ([]APIKeyUsage, error) {
	if !canonicalUUID(userID) {
		return []APIKeyUsage{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+apiKeyMetadataCols+`, c.requests, c.credits_micro
		FROM personal_api_keys k
		CROSS JOIN LATERAL (
			SELECT count(*) AS requests, COALESCE(sum(credits_micro), 0)::bigint AS credits_micro
			FROM usage_records WHERE api_key_id = k.id AND user_id = k.user_id
		) c
		WHERE k.user_id = $1::uuid ORDER BY k.created_at DESC, k.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKeyUsage{}
	for rows.Next() {
		var record APIKeyUsage
		if err := rows.Scan(append(apiKeyMetadataDest(&record.APIKeyRecord), &record.Requests, &record.CreditsMicro)...); err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RevokeAPIKey(ctx context.Context, userID, keyID string, at time.Time) (bool, error) {
	if !canonicalUUID(userID) || !canonicalUUID(keyID) {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE personal_api_keys SET revoked_at = COALESCE(revoked_at, $3)
		WHERE user_id = $1::uuid AND id = $2::uuid`, userID, keyID, at)
	return tag.RowsAffected() != 0, err
}

func revokeAPIKeysForUserExec(ctx context.Context, tx pgx.Tx, userID string, at time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE personal_api_keys SET revoked_at = $2 WHERE user_id = $1::uuid AND revoked_at IS NULL`, userID, at)
	return err
}

func lockAPIKeyOwner(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `SELECT disabled_at IS NULL FROM users WHERE id = $1::uuid FOR UPDATE`, userID).Scan(&active)
	if queryErrNoRows(err) {
		return false, nil
	}
	return active, err
}

func lockAPIKeyForAdmission(ctx context.Context, tx pgx.Tx, input ReserveQuotaInput) (*APIKeyRecord, error) {
	active, err := lockAPIKeyOwner(ctx, tx, input.UserID)
	if err != nil || !active {
		return nil, err
	}
	var key APIKeyRecord
	err = tx.QueryRow(ctx, `
		SELECT `+apiKeyMetadataCols+` FROM personal_api_keys k
		JOIN personal_accounts a ON a.user_id = k.user_id AND a.team_id = k.billing_account_id
		WHERE k.id = $1::uuid AND k.user_id = $2::uuid AND k.billing_account_id = $3::uuid
		FOR UPDATE OF k`, input.APIKeyID, input.UserID, input.TeamID).Scan(apiKeyMetadataDest(&key)...)
	if queryErrNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &key, nil
}
