package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Postgres 实现:设备凭据 / 登录流 / Release / 模型目录 / 上游供应商。

const deviceTokenCols = `id::text, user_id::text, name, platform, token_hash, token_ciphertext, token_hint, created_at, last_used_at, revoked_at`

func scanDeviceToken(rows pgx.Rows) (*DeviceTokenRecord, error) {
	var (
		t        DeviceTokenRecord
		platform *string
		userID   *string
	)
	if err := rows.Scan(&t.ID, &userID, &t.Name, &platform, &t.TokenHash, &t.TokenCiphertext, &t.TokenHint, &t.CreatedAt, &t.LastUsedAt, &t.RevokedAt); err != nil {
		return nil, err
	}
	t.UserID = derefString2(userID)
	t.Platform = derefString2(platform)
	return &t, nil
}

func (s *PostgresStore) CreateDeviceToken(ctx context.Context, record DeviceTokenRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO device_tokens (id, user_id, name, platform, token_hash, token_ciphertext, token_hint, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8::timestamptz)`,
		record.ID, record.UserID, record.Name, emptyToNil(record.Platform),
		record.TokenHash, record.TokenCiphertext, record.TokenHint, record.CreatedAt)
	return err
}

func (s *PostgresStore) FindDeviceTokenByHash(ctx context.Context, tokenHash string) (*DeviceTokenRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+deviceTokenCols+` FROM device_tokens WHERE token_hash = $1 LIMIT 1`, tokenHash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanDeviceToken(rows)
}

func (s *PostgresStore) FindDeviceTokenByID(ctx context.Context, id string) (*DeviceTokenRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+deviceTokenCols+` FROM device_tokens WHERE id = $1::uuid LIMIT 1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanDeviceToken(rows)
}

const deviceTokenListCols = `id::text, user_id::text, name, platform, '', '', token_hint, created_at, last_used_at, revoked_at`

func (s *PostgresStore) ListDeviceTokens(ctx context.Context, userID string) ([]DeviceTokenRecord, error) {
	var rows pgx.Rows
	var err error
	// 列表接口跳过 token_hash 与 token_ciphertext，避免冗余读取敏感凭据。
	if userID != "" {
		rows, err = s.pool.Query(ctx,
			`SELECT `+deviceTokenListCols+` FROM device_tokens WHERE user_id = $1::uuid ORDER BY created_at DESC, id DESC`, userID)
	} else {
		rows, err = s.pool.Query(ctx,
			`SELECT `+deviceTokenListCols+` FROM device_tokens ORDER BY created_at DESC, id DESC LIMIT 500`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceTokenRecord{}
	for rows.Next() {
		t, err := scanDeviceToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// 空筛选以 NULL 传递，避免空字符串转 uuid 失败；分页与统计使用相同成员范围。
const deviceTokenScope = `
	WHERE ($1::uuid IS NULL OR d.user_id = $1)
		AND ($2::uuid IS NULL OR EXISTS (
			SELECT 1 FROM team_members m WHERE m.team_id = $2 AND m.user_id = d.user_id
		))`

func (s *PostgresStore) ListDeviceTokensPage(ctx context.Context, filter DeviceTokenFilter) ([]DeviceTokenRecord, error) {
	// 按非空过滤条件动态拼装 WHERE，避免 generic plan 退化导致无法命中 (user_id, created_at DESC, id DESC) / (created_at DESC, id DESC) 索引。
	var conds []string
	var args []any
	if filter.UserID != "" {
		args = append(args, filter.UserID)
		conds = append(conds, "d.user_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if filter.TeamID != "" {
		args = append(args, filter.TeamID)
		conds = append(conds, "EXISTS (SELECT 1 FROM team_members m WHERE m.team_id = $"+strconv.Itoa(len(args))+"::uuid AND m.user_id = d.user_id)")
	}
	if filter.CursorCreatedAt != nil && filter.CursorID != "" {
		args = append(args, *filter.CursorCreatedAt, filter.CursorID)
		conds = append(conds, "(d.created_at, d.id) < ($"+strconv.Itoa(len(args)-1)+"::timestamptz, $"+strconv.Itoa(len(args))+"::uuid)")
	}
	if filter.ID != "" {
		args = append(args, filter.ID)
		conds = append(conds, "d.id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, filter.pageLimit())
	rows, err := s.pool.Query(ctx, `
		SELECT d.id::text, d.user_id::text, COALESCE(u.email, '(已删除)'), d.name,
			COALESCE(d.platform, ''), d.token_hint, d.created_at, d.last_used_at, d.revoked_at
		FROM device_tokens d
		LEFT JOIN users u ON u.id = d.user_id `+where+`
		ORDER BY d.created_at DESC, d.id DESC
		LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceTokenRecord{}
	for rows.Next() {
		var t DeviceTokenRecord
		if err := rows.Scan(&t.ID, &t.UserID, &t.UserEmail, &t.Name, &t.Platform, &t.TokenHint, &t.CreatedAt, &t.LastUsedAt, &t.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SummarizeDeviceTokens(ctx context.Context, filter DeviceTokenFilter, recentSince, dailySince time.Time, includeTeams, includeDaily bool) (*DeviceTokenSummary, error) {
	// 同一快照计算总览与可选分组，成员关系只参与团队分组，不会重复累计全局设备。
	const counts = `count(*), count(*) FILTER (WHERE active), count(*) FILTER (WHERE active AND recent)`
	query := `WITH devices AS (
		SELECT d.user_id, d.revoked_at IS NULL AS active, d.last_used_at,
			d.last_used_at >= $3::timestamptz AND d.last_used_at < $4::timestamptz AS recent
		FROM device_tokens d ` + deviceTokenScope + `
	) SELECT 'all' AS kind, '' AS key, ` + counts + ` FROM devices`
	args := []any{nullIfEmpty(filter.UserID), nullIfEmpty(filter.TeamID), recentSince, recentSince.Add(24 * time.Hour)}
	if includeTeams && filter.UserID == "" {
		query += `
			UNION ALL
			SELECT 'team', m.team_id::text, ` + counts + `
			FROM devices d JOIN team_members m ON m.user_id = d.user_id
			WHERE ($2::uuid IS NULL OR m.team_id = $2)
			GROUP BY m.team_id`
	}
	if includeDaily {
		query += `
			UNION ALL
			SELECT 'day', to_char(last_used_at AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD'), 0, count(*), 0
			FROM devices
			WHERE active AND last_used_at >= $5::timestamptz AND last_used_at < $4
			GROUP BY 2`
		args = append(args, dailySince)
	}
	rows, err := s.pool.Query(ctx, query+" ORDER BY 1, 2", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &DeviceTokenSummary{Teams: []DeviceTokenTeamSummary{}, Daily: []DeviceTokenDailySummary{}}
	for rows.Next() {
		var kind string
		var row DeviceTokenTeamSummary
		if err := rows.Scan(&kind, &row.TeamID, &row.Total, &row.Active, &row.RecentlyActive); err != nil {
			return nil, err
		}
		switch kind {
		case "all":
			out.Total, out.Active, out.RecentlyActive = row.Total, row.Active, row.RecentlyActive
		case "team":
			out.Teams = append(out.Teams, row)
		case "day":
			out.Daily = append(out.Daily, DeviceTokenDailySummary{Day: row.TeamID, Active: row.Active})
		}
	}
	return out, rows.Err()
}

func (s *PostgresStore) TouchDeviceToken(ctx context.Context, id string, at time.Time) error {
	// 60s 写节流：同一设备 60s 内的并发/连续请求不竞争行锁，不产生死元组。
	_, err := s.pool.Exec(ctx, `
		UPDATE device_tokens SET last_used_at = $2::timestamptz
		WHERE id = $1::uuid AND (last_used_at IS NULL OR last_used_at <= $2::timestamptz - interval '60 seconds')`, id, at)
	return err
}

func (s *PostgresStore) RevokeDeviceToken(ctx context.Context, id string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE device_tokens SET revoked_at = $2::timestamptz WHERE id = $1::uuid`, id, at)
	return err
}

func (s *PostgresStore) RevokeDeviceTokensForUser(ctx context.Context, userID string, at time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE device_tokens SET revoked_at = $2::timestamptz
		WHERE user_id = $1::uuid AND revoked_at IS NULL`, userID, at)
	return tag.RowsAffected(), err
}

// ---- login flows ----

const loginFlowCols = `id::text, poll_token_hash, status, user_id::text, device_name, device_platform, created_at, expires_at, authorized_at, consumed_at, token_id::text, last_polled_at`

func scanLoginFlow(rows pgx.Rows) (*LoginFlowRecord, error) {
	var (
		f        LoginFlowRecord
		userID   *string
		platform *string
		tokenID  *string
		status   string
	)
	if err := rows.Scan(&f.ID, &f.PollTokenHash, &status, &userID, &f.DeviceName, &platform, &f.CreatedAt, &f.ExpiresAt, &f.AuthorizedAt, &f.ConsumedAt, &tokenID, &f.LastPolledAt); err != nil {
		return nil, err
	}
	f.Status = LoginFlowStatus(status)
	f.UserID = derefString2(userID)
	f.DevicePlatform = derefString2(platform)
	f.TokenID = derefString2(tokenID)
	return &f, nil
}

func (s *PostgresStore) CreateLoginFlow(ctx context.Context, record LoginFlowRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO login_flows (id, poll_token_hash, status, device_name, device_platform, created_at, expires_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6::timestamptz, $7::timestamptz)`,
		record.ID, record.PollTokenHash, string(record.Status),
		record.DeviceName, emptyToNil(record.DevicePlatform), record.CreatedAt, record.ExpiresAt)
	return err
}

func (s *PostgresStore) GetLoginFlow(ctx context.Context, id string) (*LoginFlowRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+loginFlowCols+` FROM login_flows WHERE id = $1::uuid LIMIT 1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanLoginFlow(rows)
}

func (s *PostgresStore) UpdateLoginFlow(ctx context.Context, id string, patch UpdateLoginFlowPatch) (*LoginFlowRecord, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE login_flows SET
			status = COALESCE($2, status),
			user_id = COALESCE($3::uuid, user_id),
			authorized_at = COALESCE($4::timestamptz, authorized_at),
			consumed_at = COALESCE($5::timestamptz, consumed_at),
			token_id = COALESCE($6::uuid, token_id),
			last_polled_at = COALESCE($7::timestamptz, last_polled_at)
		WHERE id = $1::uuid
		RETURNING `+loginFlowCols,
		id, nullableFlowStatus(patch.Status), nullableStrPtr(patch.UserID),
		nullableTime(patch.AuthorizedAt), nullableTime(patch.ConsumedAt),
		nullableStrPtr(patch.TokenID), nullableTime(patch.LastPolledAt))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanLoginFlow(rows)
}

func (s *PostgresStore) UpdateLoginFlowIfStatus(ctx context.Context, id string, expected LoginFlowStatus, patch UpdateLoginFlowPatch) (*LoginFlowRecord, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE login_flows SET
			status = COALESCE($2, status),
			user_id = COALESCE($3::uuid, user_id),
			authorized_at = COALESCE($4::timestamptz, authorized_at),
			consumed_at = COALESCE($5::timestamptz, consumed_at),
			token_id = COALESCE($6::uuid, token_id),
			last_polled_at = COALESCE($7::timestamptz, last_polled_at)
		WHERE id = $1::uuid AND status = $8
		RETURNING `+loginFlowCols,
		id, nullableFlowStatus(patch.Status), nullableStrPtr(patch.UserID),
		nullableTime(patch.AuthorizedAt), nullableTime(patch.ConsumedAt),
		nullableStrPtr(patch.TokenID), nullableTime(patch.LastPolledAt), string(expected))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanLoginFlow(rows)
}

func (s *PostgresStore) DeleteExpiredLoginFlows(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM login_flows WHERE expires_at < $1::timestamptz`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) RevokeLoginFlowsForUser(ctx context.Context, userID string, _ time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE login_flows SET status = 'expired'
		WHERE user_id = $1::uuid AND status IN ('pending', 'authorized')`, userID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) ConsumeLoginFlow(ctx context.Context, id string, consumedAt time.Time) (*LoginFlowRecord, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE login_flows SET status = 'consumed', consumed_at = $2::timestamptz
		WHERE id = $1::uuid AND status = 'authorized'
		RETURNING `+loginFlowCols, id, consumedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanLoginFlow(rows)
}

func nullableFlowStatus(s *LoginFlowStatus) any {
	if s == nil {
		return nil
	}
	return string(*s)
}

func nullableStrPtr(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

func emptyToNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---- releases ----

const releaseCols = `revision, content, published_at, published_by::text, is_active`

func scanRelease(rows pgx.Rows) (*ReleaseRecord, error) {
	var (
		r           ReleaseRecord
		publishedBy *string
	)
	if err := rows.Scan(&r.Revision, &r.Content, &r.PublishedAt, &publishedBy, &r.IsActive); err != nil {
		return nil, err
	}
	r.PublishedBy = derefString2(publishedBy)
	return &r, nil
}

func (s *PostgresStore) InsertRelease(ctx context.Context, input InsertReleaseInput) (*ReleaseRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		INSERT INTO builtin_releases (revision, content, published_by, is_active)
		VALUES ($1, $2, $3::uuid, NOT EXISTS (SELECT 1 FROM builtin_releases WHERE is_active))
		RETURNING `+releaseCols,
		input.Revision, input.Content, emptyToNil(input.PublishedBy))
	if err != nil {
		if uniqueViolation(err) {
			return nil, fmt.Errorf("%w: %d", ErrReleaseTaken, input.Revision)
		}
		return nil, err
	}
	if !rows.Next() {
		err := rows.Err()
		rows.Close()
		if err != nil && uniqueViolation(err) {
			return nil, fmt.Errorf("%w: %d", ErrReleaseTaken, input.Revision)
		}
		return nil, err
	}
	record, err := scanRelease(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

func (s *PostgresStore) ListReleases(ctx context.Context) ([]ReleaseRecord, error) {
	// 版本列表只返回元信息，不拉取每个历史版本的巨型 content JSONB。
	rows, err := s.pool.Query(ctx, `SELECT revision, NULL::jsonb, published_at, published_by::text, is_active FROM builtin_releases ORDER BY revision DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReleaseRecord{}
	for rows.Next() {
		r, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetRelease(ctx context.Context, revision int64) (*ReleaseRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+releaseCols+` FROM builtin_releases WHERE revision = $1 LIMIT 1`, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanRelease(rows)
}

func (s *PostgresStore) GetActiveReleaseRevision(ctx context.Context) (*int64, error) {
	var revision *int64
	err := s.pool.QueryRow(ctx, `SELECT (SELECT revision FROM builtin_releases WHERE is_active LIMIT 1)`).Scan(&revision)
	return revision, err
}

func (s *PostgresStore) GetActiveRelease(ctx context.Context) (*ReleaseRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+releaseCols+` FROM builtin_releases WHERE is_active LIMIT 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanRelease(rows)
}

func (s *PostgresStore) ActivateRelease(ctx context.Context, revision int64) (*ReleaseRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx,
		`UPDATE builtin_releases SET is_active = false WHERE is_active AND revision <> $1`, revision); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `UPDATE builtin_releases SET is_active = true WHERE revision = $1 RETURNING `+releaseCols, revision)
	if err != nil {
		return nil, err
	}
	if !rows.Next() {
		rows.Close()
		return nil, rows.Err()
	}
	record, err := scanRelease(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return record, nil
}

func (s *PostgresStore) GetMaxReleaseRevision(ctx context.Context) (*int64, error) {
	var max *int64
	if err := s.pool.QueryRow(ctx, `SELECT max(revision) AS max_revision FROM builtin_releases`).Scan(&max); err != nil {
		return nil, err
	}
	return max, nil
}

// ---- models ----

const modelCols = `model_id, display_name, upstream_model, upstream_provider_id::text,
	input_price_per_mtok::text, output_price_per_mtok::text,
	cache_read_price_per_mtok::text, cache_write_price_per_mtok::text,
	off_peak_multiplier::text, config_mode, model_config, enabled, sort_order, created_at, updated_at`

func scanModel(rows pgx.Rows) (*PlatformModelRecord, error) {
	var (
		m          PlatformModelRecord
		upstream   *string
		providerID *string
		inP, outP  *string
		crP, cwP   *string
		offPeak    *string
	)
	if err := rows.Scan(&m.ModelID, &m.DisplayName, &upstream, &providerID, &inP, &outP, &crP, &cwP, &offPeak, &m.ConfigMode, &m.ModelConfig, &m.Enabled, &m.SortOrder, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, err
	}
	m.UpstreamModel = derefString2(upstream)
	m.UpstreamProviderID = derefString2(providerID)
	m.InputPricePerMtok, m.OutputPricePerMtok = derefString2(inP), derefString2(outP)
	m.CacheReadPricePerMtok, m.CacheWritePricePerMtok = derefString2(crP), derefString2(cwP)
	m.OffPeakMultiplier = derefString2(offPeak)
	if m.OffPeakMultiplier == "" {
		m.OffPeakMultiplier = "1.000000"
	}
	if m.ConfigMode == "" {
		m.ConfigMode = "recommended"
	}
	return &m, nil
}

func (s *PostgresStore) ListModels(ctx context.Context, includeDisabled bool) ([]PlatformModelRecord, error) {
	cond := " WHERE enabled"
	if includeDisabled {
		cond = ""
	}
	rows, err := s.pool.Query(ctx, `SELECT `+modelCols+` FROM platform_models`+cond+` ORDER BY sort_order ASC, model_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlatformModelRecord{}
	for rows.Next() {
		m, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetModel(ctx context.Context, modelID string) (*PlatformModelRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+modelCols+` FROM platform_models WHERE model_id = $1 LIMIT 1`, modelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanModel(rows)
}

func (s *PostgresStore) UpsertModel(ctx context.Context, input UpsertModelInput) (*PlatformModelRecord, error) {
	cacheRead := "0"
	if input.CacheReadPricePerMtok != nil {
		cacheRead = *input.CacheReadPricePerMtok
	}
	cacheWrite := "0"
	if input.CacheWritePricePerMtok != nil {
		cacheWrite = *input.CacheWritePricePerMtok
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	sortOrder := int64(0)
	if input.SortOrder != nil {
		sortOrder = *input.SortOrder
	}
	offPeak := "1"
	if input.OffPeakMultiplier != nil {
		offPeak = *input.OffPeakMultiplier
	}
	// upstreamModel / upstreamProviderId:缺省=保持、显式=覆盖(可为空串清除)。
	rows, err := s.pool.Query(ctx, `
		INSERT INTO platform_models (
			model_id, display_name, upstream_model, upstream_provider_id,
			input_price_per_mtok, output_price_per_mtok,
			cache_read_price_per_mtok, cache_write_price_per_mtok,
			off_peak_multiplier, enabled, sort_order
		) VALUES (
			$1, $2, $3, $4::uuid,
			$5::numeric, $6::numeric, $7::numeric, $8::numeric, $9::numeric, $10, $11
		)
		ON CONFLICT (model_id) DO UPDATE SET
			display_name = EXCLUDED.display_name,
			upstream_model = CASE WHEN $12::boolean THEN EXCLUDED.upstream_model ELSE platform_models.upstream_model END,
			upstream_provider_id = CASE WHEN $13::boolean THEN EXCLUDED.upstream_provider_id ELSE platform_models.upstream_provider_id END,
			input_price_per_mtok = EXCLUDED.input_price_per_mtok,
			output_price_per_mtok = EXCLUDED.output_price_per_mtok,
			cache_read_price_per_mtok = EXCLUDED.cache_read_price_per_mtok,
			cache_write_price_per_mtok = EXCLUDED.cache_write_price_per_mtok,
			off_peak_multiplier = EXCLUDED.off_peak_multiplier,
			enabled = EXCLUDED.enabled,
			sort_order = EXCLUDED.sort_order,
			updated_at = now()
		RETURNING `+modelCols,
		input.ModelID, input.DisplayName,
		nullIfEmpty(input.UpstreamModel), nullIfEmpty(input.UpstreamProviderID),
		input.InputPricePerMtok, input.OutputPricePerMtok, cacheRead, cacheWrite,
		offPeak, enabled, sortOrder,
		input.ProvideUpstreamModel, input.ProvideUpstreamProviderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanModel(rows)
}

func (s *PostgresStore) SetModelConfig(ctx context.Context, modelID, mode string, config []byte) (*PlatformModelRecord, error) {
	var configValue any
	if len(config) > 0 {
		configValue = string(config)
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE platform_models
		SET config_mode = $2, model_config = $3::jsonb, updated_at = now()
		WHERE model_id = $1
		RETURNING `+modelCols, modelID, mode, configValue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanModel(rows)
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *PostgresStore) DeleteModel(ctx context.Context, modelID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM platform_models WHERE model_id = $1 RETURNING model_id`, modelID)
	return tag.RowsAffected() > 0, err
}

// ---- upstream providers ----

const providerCols = `id::text, name, base_url, protocol, api_key_ciphertext, api_key_hint, anthropic_version, timeout_ms, enabled,
	COALESCE(disabled_mode, '') AS disabled_mode, auto_disabled_at, COALESCE(auto_disabled_reason, ''),
	consecutive_failures, last_test_at, last_test_ok, last_test_status, last_test_latency_ms,
	COALESCE(last_test_model, ''), COALESCE(last_test_detail, '')`

func scanProvider(rows pgx.Rows) (*UpstreamProviderRecord, error) {
	var (
		p          UpstreamProviderRecord
		apiKey     *string
		hint       *string
		version    *string
		timeout    *int64
		autoReason *string
		lastModel  *string
		lastDetail *string
		protocol   string
	)
	if err := rows.Scan(&p.ID, &p.Name, &p.BaseURL, &protocol, &apiKey, &hint, &version, &timeout, &p.Enabled,
		&p.DisabledMode, &p.AutoDisabledAt, &autoReason, &p.ConsecutiveFailures,
		&p.LastTestAt, &p.LastTestOk, &p.LastTestStatus, &p.LastTestLatencyMs, &lastModel, &lastDetail); err != nil {
		return nil, err
	}
	p.Protocol = UpstreamProtocol(protocol)
	p.APIKeyCiphertext, p.APIKeyHint = derefString2(apiKey), derefString2(hint)
	p.AnthropicVersion = derefString2(version)
	p.AutoDisabledReason = derefString2(autoReason)
	p.LastTestModel, p.LastTestDetail = derefString2(lastModel), derefString2(lastDetail)
	p.TimeoutMs = derefInt64Ptr(timeout)
	return &p, nil
}

func derefInt64Ptr(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (s *PostgresStore) ListUpstreamProviders(ctx context.Context, includeDisabled bool) ([]UpstreamProviderRecord, error) {
	cond := " WHERE enabled"
	if includeDisabled {
		cond = ""
	}
	rows, err := s.pool.Query(ctx, `SELECT `+providerCols+` FROM upstream_providers`+cond+` ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UpstreamProviderRecord{}
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetUpstreamProvider(ctx context.Context, id string) (*UpstreamProviderRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+providerCols+` FROM upstream_providers WHERE id = $1::uuid LIMIT 1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanProvider(rows)
}

func (s *PostgresStore) CreateUpstreamProvider(ctx context.Context, input CreateUpstreamProviderInput) (*UpstreamProviderRecord, error) {
	rows, err := s.pool.Query(ctx, `
		INSERT INTO upstream_providers (
			name, base_url, protocol, api_key_ciphertext, api_key_hint,
			anthropic_version, timeout_ms, enabled
		) VALUES (
			trim($1), $2, $3, $4, $5, $6, $7, $8
		)
		RETURNING `+providerCols,
		input.Name, input.BaseURL, string(input.Protocol),
		emptyToNil(input.APIKeyCiphertext), emptyToNil(input.APIKeyHint),
		input.AnthropicVersion, input.TimeoutMs, derefBool(input.Enabled, true))
	if err != nil {
		if uniqueViolation(err) {
			return nil, fmt.Errorf("%w: %s", ErrProviderNameTaken, strings.TrimSpace(input.Name))
		}
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			if uniqueViolation(err) {
				return nil, fmt.Errorf("%w: %s", ErrProviderNameTaken, strings.TrimSpace(input.Name))
			}
			return nil, err
		}
		return nil, nil
	}
	return scanProvider(rows)
}

type upstreamProviderUpdateQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func updateUpstreamProvider(ctx context.Context, query upstreamProviderUpdateQuerier, id string, patch UpdateUpstreamProviderPatch) (*UpstreamProviderRecord, error) {
	rows, err := query.Query(ctx, `
		UPDATE upstream_providers SET
			name = COALESCE($2, name),
			base_url = COALESCE($3, base_url),
			protocol = COALESCE($4, protocol),
			api_key_ciphertext = CASE WHEN $5::boolean THEN $6 ELSE api_key_ciphertext END,
			api_key_hint = CASE WHEN $5::boolean THEN $7 ELSE api_key_hint END,
			anthropic_version = CASE WHEN $8::boolean THEN $9 ELSE anthropic_version END,
			timeout_ms = CASE WHEN $10::boolean THEN $11 ELSE timeout_ms END,
			enabled = COALESCE($12::boolean, enabled)
		WHERE id = $1::uuid
		RETURNING `+providerCols,
		id, patch.Name, patch.BaseURL, nullableProtocol(patch.Protocol),
		patch.ProvideAPIKey, emptyToNil(patch.APIKeyCiphertext), emptyToNil(patch.APIKeyHint),
		patch.ProvideAnthropicVersion, patch.AnthropicVersion,
		patch.ProvideTimeoutMs, patch.TimeoutMs,
		patch.Enabled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanProvider(rows)
}

func (s *PostgresStore) UpdateUpstreamProvider(ctx context.Context, id string, patch UpdateUpstreamProviderPatch) (*UpstreamProviderRecord, error) {
	if patch.Protocol == nil && (patch.Enabled == nil || !*patch.Enabled) {
		return updateUpstreamProvider(ctx, s.pool, id, patch)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := lockUpstreamRouteProtocolPolicy(ctx, tx); err != nil {
		return nil, err
	}
	var currentProtocol string
	err = tx.QueryRow(ctx, `SELECT protocol FROM upstream_providers WHERE id = $1::uuid FOR UPDATE`, id).Scan(&currentProtocol)
	if queryErrNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	protocol := UpstreamProtocol(currentProtocol)
	if patch.Protocol != nil {
		protocol = *patch.Protocol
	}
	if err := validateProviderRouteProtocolTx(ctx, tx, id, protocol); err != nil {
		return nil, err
	}
	provider, err := updateUpstreamProvider(ctx, tx, id, patch)
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return provider, nil
}

func nullableProtocol(p *UpstreamProtocol) any {
	if p == nil {
		return nil
	}
	return string(*p)
}

func (s *PostgresStore) DeleteUpstreamProvider(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM upstream_providers WHERE id = $1::uuid RETURNING id`, id)
	return tag.RowsAffected() > 0, err
}

func (s *PostgresStore) RecordProviderTestResult(ctx context.Context, id string, result ProviderTestOutcome) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE upstream_providers SET
			last_test_at = now(), last_test_ok = $2, last_test_kind = $3, last_test_status = $4,
			last_test_latency_ms = $5, last_test_model = $6, last_test_detail = $7
		WHERE id = $1::uuid`,
		id, result.OK, result.Kind, result.Status, result.LatencyMs,
		emptyToNil(result.Model), emptyToNil(result.Detail))
	return err
}

func (s *PostgresStore) ReportUpstreamFailure(ctx context.Context, id, reason string, threshold int64) (bool, error) {
	// 单语句原子「计数 + 条件熔断」;threshold>0 闸门对应文档口径(0=关闭熔断)。
	// 返回值必须是「本次调用触发的停用」,而不是 disabled_mode 的现值:
	// 重新启用后 PG 会保留历史 auto 标记(TS PG 实现的返回 bug),用 enabled 一起判定。
	rows, err := s.pool.Query(ctx, `
		UPDATE upstream_providers SET
			consecutive_failures = consecutive_failures + 1,
			enabled = CASE WHEN $3::boolean AND consecutive_failures + 1 >= $2 THEN false ELSE enabled END,
			disabled_mode = CASE WHEN $3::boolean AND consecutive_failures + 1 >= $2 THEN 'auto' ELSE disabled_mode END,
			auto_disabled_at = CASE WHEN $3::boolean AND consecutive_failures + 1 >= $2 THEN now() ELSE auto_disabled_at END,
			auto_disabled_reason = CASE WHEN $3::boolean AND consecutive_failures + 1 >= $2 THEN $4 ELSE auto_disabled_reason END
		WHERE id = $1::uuid AND enabled
		RETURNING (COALESCE(disabled_mode, '') = 'auto' AND NOT enabled) AS fused`,
		id, threshold, threshold > 0, reason)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var fused bool
	if err := rows.Scan(&fused); err != nil {
		return false, err
	}
	return fused, nil
}

func (s *PostgresStore) ReportUpstreamSuccess(ctx context.Context, id string) error {
	// 仅在存在连续失败计数时清零，避免健康状态下所有并发请求竞争同一供应商行写锁并产生无意义 WAL 与死元组。
	_, err := s.pool.Exec(ctx, `UPDATE upstream_providers SET consecutive_failures = 0 WHERE id = $1::uuid AND consecutive_failures > 0`, id)
	return err
}
