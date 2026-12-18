package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/vam12375/shucode-platform/server/internal/credits"
	"github.com/vam12375/shucode-platform/server/internal/pricing"
)

// Postgres 实现:定价文档 / 审计与额度流水 / 配置 KV / 用量与配额临界区。

// ---- model pricing(内容版本乐观锁,advisory 锁 + FOR UPDATE) ----

func (s *PostgresStore) GetModelPricing(ctx context.Context) (*PricingDocSnapshot, error) {
	var value []byte
	err := s.pool.QueryRow(ctx, `SELECT value FROM platform_config WHERE key = $1 LIMIT 1`, pricing.ModelPricingKVKey).Scan(&value)
	if err != nil {
		if queryErrNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return parsePricingBytes(value), nil
}

func parsePricingBytes(raw []byte) *PricingDocSnapshot {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return pricing.ParseDoc(value)
}

// nullableBytes:jsonb 可空参数(nil 原样写 null)。
func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func (s *PostgresStore) SaveModelPricing(ctx context.Context, entries []PricingEntry, expectedVersion string) (*PricingDocSnapshot, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// advising 锁 + FOR UPDATE:读版本、比版本、写文档在同一临界区,
	// 内容版本即锁依据(旧 KV 数据无 version 列也不影响,版本按内容现算)。
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, pricing.ModelPricingKVKey); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT value FROM platform_config WHERE key = $1 FOR UPDATE`, pricing.ModelPricingKVKey)
	if err != nil {
		return nil, err
	}
	var currentRaw []byte
	hasRow := rows.Next()
	if hasRow {
		if err := rows.Scan(&currentRaw); err != nil {
			rows.Close()
			return nil, err
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// KV 现值缺省/非对象 ⇒ 乐观锁前置版本 = 空文档版本(与 TS 一致)。
	currentVersion := pricing.EmptyVersion
	if hasRow {
		if snapshot := parsePricingBytes(currentRaw); snapshot != nil {
			currentVersion = snapshot.Version
		}
	}
	if currentVersion != expectedVersion {
		return nil, nil
	}
	doc, err := pricingEntriesDoc(entries)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO platform_config (key, value, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		pricing.ModelPricingKVKey, doc); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &PricingDocSnapshot{Entries: entries, Version: pricing.ComputeDocVersion(entries)}, nil
}

// snapshotNilEmpty 判断 KV 现值是否视为「不存在」(非对象/缺 entries)。
func snapshotNilEmpty(raw []byte) bool {
	return parsePricingBytes(raw) == nil
}

func pricingEntriesDoc(entries []PricingEntry) ([]byte, error) {
	out := []byte{'{', '"', 'e', 'n', 't', 'r', 'i', 'e', 's', '"', ':', '['}
	for i, entry := range entries {
		if i > 0 {
			out = append(out, ',')
		}
		raw, err := entry.MarshalJSON()
		if err != nil {
			return nil, err
		}
		out = append(out, raw...)
	}
	out = append(out, ']', '}')
	return out, nil
}

// ---- admin audit ----

func (s *PostgresStore) InsertAuditLog(ctx context.Context, entry InsertAuditLogInput) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO admin_audit_logs (event_id, actor_user_id, action, target_type, target_id, detail, team_id)
		VALUES (NULLIF($7, ''), $1::uuid, $2, $3, $4, $5, $6::uuid)
		ON CONFLICT DO NOTHING`,
		emptyToNil(entry.ActorUserID), entry.Action, emptyToNil(entry.TargetType), emptyToNil(entry.TargetID),
		nullableBytes(entry.Detail), nullIfEmpty(entry.TeamID), entry.EventID)
	return err
}

func (s *PostgresStore) ListAuditLogs(ctx context.Context, filter AuditLogFilter) ([]AdminAuditLogView, error) {
	// 按实际过滤条件动态构建 WHERE，避免 pgx generic plan 退化导致索引失效。
	var conds []string
	var args []any
	if filter.ActorUserID != "" {
		args = append(args, filter.ActorUserID)
		conds = append(conds, "a.actor_user_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if filter.TeamID != "" {
		args = append(args, filter.TeamID)
		conds = append(conds, "a.team_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if filter.CursorCreatedAt != nil && filter.CursorID != "" {
		args = append(args, *filter.CursorCreatedAt, filter.CursorID)
		conds = append(conds, "(a.created_at, a.id) < ($"+strconv.Itoa(len(args)-1)+"::timestamptz, $"+strconv.Itoa(len(args))+"::uuid)")
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, int64(clampLimit(filter.Limit)))
	rows, err := s.pool.Query(ctx, `
		SELECT a.id::text, COALESCE(a.team_id::text,''), a.actor_user_id::text, a.action, a.target_type, a.target_id, a.detail, a.created_at, u.email
		FROM admin_audit_logs a
		LEFT JOIN users u ON u.id = a.actor_user_id
		`+where+`
		ORDER BY a.created_at DESC, a.id DESC
		LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdminAuditLogView{}
	for rows.Next() {
		var (
			v          AdminAuditLogView
			actorID    *string
			email      *string
			targetType *string
			targetID   *string
			detail     []byte
		)
		if err := rows.Scan(&v.ID, &v.TeamID, &actorID, &v.Action, &targetType, &targetID, &detail, &v.CreatedAt, &email); err != nil {
			return nil, err
		}
		v.ActorUserID = derefString2(actorID)
		v.TargetType = derefString2(targetType)
		v.TargetID = derefString2(targetID)
		v.Detail = detail
		v.ActorEmail = derefString2(email)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *PostgresStore) InsertQuotaAdjustment(ctx context.Context, entry InsertQuotaAdjustmentInput) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO team_quota_adjustments (
			team_id, actor_user_id, action,
			old_quota_credits, new_quota_credits, old_unlimited, new_unlimited
		) VALUES (
			$1::uuid, $2::uuid, $3, $4::numeric, $5::numeric, $6, $7)`,
		entry.TeamID, emptyToNil(entry.ActorUserID), entry.Action,
		entry.OldQuotaCredits, entry.NewQuotaCredits, entry.OldUnlimited, entry.NewUnlimited)
	return err
}

func (s *PostgresStore) ListQuotaAdjustments(ctx context.Context, teamID string, limit int64) ([]TeamQuotaAdjustmentView, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT q.id::text, q.action, q.old_quota_credits::text, q.new_quota_credits::text, q.old_unlimited, q.new_unlimited, q.created_at, u.email
		FROM team_quota_adjustments q
		LEFT JOIN users u ON u.id = q.actor_user_id
		WHERE q.team_id = $1::uuid AND q.action <> 'initial_grant'
		ORDER BY q.created_at DESC
		LIMIT $2`, teamID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamQuotaAdjustmentView{}
	for rows.Next() {
		var (
			v          TeamQuotaAdjustmentView
			email      *string
			oldQ, newQ *string
		)
		if err := rows.Scan(&v.ID, &v.Action, &oldQ, &newQ, &v.OldUnlimited, &v.NewUnlimited, &v.CreatedAt, &email); err != nil {
			return nil, err
		}
		v.OldQuotaCredits, v.NewQuotaCredits = derefString2(oldQ), derefString2(newQ)
		v.ActorEmail = derefString2(email)
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- config kv ----

func (s *PostgresStore) GetConfigValue(ctx context.Context, key string) ([]byte, error) {
	if val, handled, err := s.getMediaCompatConfigValue(ctx, key); handled {
		return val, err
	}
	rows, err := s.pool.Query(ctx, `SELECT value FROM platform_config WHERE key = $1 LIMIT 1`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var value []byte
	if err := rows.Scan(&value); err != nil {
		return nil, err
	}
	return value, nil
}

func (s *PostgresStore) GetConfigValues(ctx context.Context, keys []string) (map[string][]byte, error) {
	values := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return values, nil
	}
	regular := make([]string, 0, len(keys))
	for _, key := range keys {
		if val, handled, err := s.getMediaCompatConfigValue(ctx, key); handled {
			if err != nil {
				return nil, err
			}
			if len(val) > 0 {
				values[key] = val
			}
			continue
		}
		regular = append(regular, key)
	}
	if len(regular) == 0 {
		return values, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT key, value FROM platform_config WHERE key = ANY($1::text[])`, regular)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, rows.Err()
}

func (s *PostgresStore) SetConfigValue(ctx context.Context, key string, value []byte) error {
	if handled, err := s.setMediaCompatConfigValue(ctx, key, value); handled {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO platform_config (key, value, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, key, value)
	return err
}

// ---- usage ----

const usageCols = `id::text, request_id, user_id::text, team_id::text, COALESCE(billing_binding_id::text, '') AS billing_binding_id, COALESCE(device_token_id::text, '') AS device_token_id,
	model, upstream_model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens,
	credits_micro, status, error_type, client_ip, latency_ms, COALESCE(provider_id::text, '') AS provider_id, created_at, price_snapshot,
	COALESCE(reasoning_effort, ''), reasoning_budget_tokens, COALESCE(api_key_id::text, '')`

const usageColsNoPriceSnapshot = `id::text, request_id, user_id::text, team_id::text, COALESCE(billing_binding_id::text, '') AS billing_binding_id, COALESCE(device_token_id::text, '') AS device_token_id,
	model, upstream_model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens,
	credits_micro, status, error_type, client_ip, latency_ms, COALESCE(provider_id::text, '') AS provider_id, created_at, NULL::bytea,
	COALESCE(reasoning_effort, ''), reasoning_budget_tokens, COALESCE(api_key_id::text, '')`

func scanUsage(rows pgx.Rows) (*UsageRecord, error) {
	var (
		u             UsageRecord
		errorType     *string
		clientIP      *string
		latency       *int64
		status        string
		priceSnapshot []byte
	)
	if err := rows.Scan(&u.ID, &u.RequestID, &u.UserID, &u.TeamID, &u.BillingBindingID, &u.DeviceTokenID,
		&u.Model, &u.UpstreamModel, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheCreationTokens,
		&u.CreditsMicro, &status, &errorType, &clientIP, &latency, &u.ProviderID, &u.CreatedAt, &priceSnapshot,
		&u.ReasoningEffort, &u.ReasoningBudgetTokens, &u.APIKeyID); err != nil {
		return nil, err
	}
	u.Status = UsageStatus(status)
	u.ErrorType = derefString2(errorType)
	u.ClientIP = derefString2(clientIP)
	u.LatencyMs = latency
	if len(priceSnapshot) > 0 {
		if err := json.Unmarshal(priceSnapshot, &u.PriceSnapshot); err != nil {
			return nil, err
		}
	}
	return &u, nil
}

func (s *PostgresStore) InsertUsage(ctx context.Context, record UsageRecord) error {
	if record.APIKeyID != "" {
		return ErrReservationMismatch
	}
	if record.ID == "" {
		record.ID = newUUID()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := insertUsageExec(ctx, tx, record); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PG 只保存微秒，pgx 默认截去更小单位。闭区间起点必须向上取整，
// 否则 xx:00:00.000000001 会误包含 xx:00:00.000000 的记录。
func usageLowerBound(from *time.Time) any {
	if from == nil {
		return nil
	}
	return from.Add(time.Microsecond - time.Nanosecond).Truncate(time.Microsecond)
}

// listUsageWhere:按实际非空过滤条件动态拼装 WHERE，消除 pgx 缓存执行计划下的 generic plan 索引退化，
// 并允许 api_key_id 命中带 WHERE api_key_id IS NOT NULL 的部分覆盖索引。
// 始终返回以 WHERE 开头的子句（无条件时为 WHERE TRUE），供调用方直接追加 AND 条件。
func listUsageWhere(filter UsageFilter) (string, []any) {
	var conds []string
	var args []any
	if filter.From != nil {
		args = append(args, usageLowerBound(filter.From))
		conds = append(conds, "created_at >= $"+strconv.Itoa(len(args))+"::timestamptz")
	}
	if filter.To != nil {
		args = append(args, *filter.To)
		conds = append(conds, "created_at <= $"+strconv.Itoa(len(args))+"::timestamptz")
	}
	if filter.TeamID != "" {
		args = append(args, filter.TeamID)
		conds = append(conds, "team_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if filter.UserID != "" {
		args = append(args, filter.UserID)
		conds = append(conds, "user_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if filter.Model != "" {
		args = append(args, filter.Model)
		conds = append(conds, "model = $"+strconv.Itoa(len(args)))
	}
	if filter.ProviderID != "" {
		args = append(args, filter.ProviderID)
		conds = append(conds, "provider_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if filter.Status != "" {
		args = append(args, string(filter.Status))
		conds = append(conds, "status = $"+strconv.Itoa(len(args)))
	}
	if filter.CursorCreatedAt != nil {
		args = append(args, *filter.CursorCreatedAt, nullIfEmpty(filter.CursorID))
		conds = append(conds, "(created_at, id) < ($"+strconv.Itoa(len(args)-1)+"::timestamptz, $"+strconv.Itoa(len(args))+"::uuid)")
	}
	if filter.RequestID != "" {
		args = append(args, filter.RequestID)
		conds = append(conds, "request_id = $"+strconv.Itoa(len(args)))
	}
	if filter.Models != nil {
		args = append(args, filter.Models)
		conds = append(conds, "model = ANY($"+strconv.Itoa(len(args))+"::text[])")
	}
	if filter.APIKeyID != "" {
		args = append(args, filter.APIKeyID)
		conds = append(conds, "api_key_id = $"+strconv.Itoa(len(args))+"::uuid")
	}
	if len(conds) == 0 {
		return "WHERE TRUE", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func listUsageQuery(filter UsageFilter, limit int64, columns string) (string, []any) {
	where, args := listUsageWhere(filter)
	// 多模型筛选追加了 text[] 参数，导出的固定 LIMIT $11 曾误指该数组。
	// 统一按 WHERE 实参数量生成 LIMIT，并以 id 打破同时间并列，保证游标分页不漏单。
	query := `SELECT ` + columns + ` FROM usage_records ` + where +
		` ORDER BY created_at DESC, id DESC LIMIT $` + strconv.Itoa(len(args)+1)
	return query, append(args, limit)
}

func nullableUsageStatus(s UsageStatus) any {
	if s == "" {
		return nil
	}
	return string(s)
}

func (s *PostgresStore) ListUsageCSV(ctx context.Context, filter UsageFilter, max int64, includeRouting bool) ([]UsageCSVRow, error) {
	limit := usageExportLimit(max)
	out := make([]UsageCSVRow, 0, min(limit, UsageExportStreamBatchSize))
	_, err := s.StreamUsageCSV(ctx, filter, limit, includeRouting, UsageExportStreamBatchSize, func(batch UsageCSVBatch) error {
		out = append(out, batch.Rows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// StreamUsageCSV 按 (created_at DESC, id DESC) 游标分批读取并回调，
// 保持单次导出堆内存为 O(batchSize)，避免 10 万行 CSV 在 512m 容器内造成堆峰值。
func (s *PostgresStore) StreamUsageCSV(ctx context.Context, filter UsageFilter, max int64, includeRouting bool, batchSize int64, onBatch func(UsageCSVBatch) error) (int64, error) {
	limit := usageExportLimit(max)
	if batchSize <= 0 || batchSize > limit {
		batchSize = min(UsageExportStreamBatchSize, limit)
	}
	columns := `id::text, created_at, request_id, user_id::text, team_id::text, COALESCE(device_token_id::text, ''),
		model, COALESCE(reasoning_effort, ''), reasoning_budget_tokens, input_tokens, output_tokens,
		cache_read_tokens, cache_creation_tokens, credits_micro, status, COALESCE(error_type, ''), latency_ms`
	if includeRouting {
		columns += `, upstream_model, COALESCE(provider_id::text, ''), COALESCE(client_ip, '')`
	}

	// 只看首批长度无法给出完整响应头，逐页读最新快照还可能混入补记的历史用量。
	// 同一只读快照内探测至多 limit+1 条，避免 COUNT 扫描全部历史。
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	where, params := listUsageWhere(filter)
	probe := "SELECT count(*) FROM (SELECT 1 FROM usage_records " + where +
		" LIMIT $" + strconv.Itoa(len(params)+1) + ") AS bounded"
	var matches int64
	if err := tx.QueryRow(ctx, probe, append(params, limit+1)...).Scan(&matches); err != nil {
		return 0, err
	}
	count := min(matches, limit)
	var total int64
	pageFilter := filter
	batch := make([]UsageCSVRow, 0, min(batchSize, count))

	for total < count {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		remaining := count - total
		fetch := min(batchSize, remaining)
		query, args := listUsageQuery(pageFilter, fetch, columns)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return total, err
		}
		batch = batch[:0]
		var row UsageCSVRow
		fields := []any{&row.ID, &row.CreatedAt, &row.RequestID, &row.UserID, &row.TeamID, &row.DeviceTokenID,
			&row.Model, &row.ReasoningEffort, &row.ReasoningBudgetTokens, &row.InputTokens, &row.OutputTokens,
			&row.CacheReadTokens, &row.CacheCreationTokens, &row.CreditsMicro, &row.Status, &row.ErrorType, &row.LatencyMs}
		if includeRouting {
			fields = append(fields, &row.UpstreamModel, &row.ProviderID, &row.ClientIP)
		}
		for rows.Next() {
			if err := rows.Scan(fields...); err != nil {
				rows.Close()
				return total, err
			}
			batch = append(batch, row)
		}
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return total, rowsErr
		}
		if int64(len(batch)) != fetch {
			return total, fmt.Errorf("用量导出快照记录数不一致")
		}
		last := batch[len(batch)-1]
		lastAt := last.CreatedAt
		pageFilter.CursorCreatedAt = &lastAt
		pageFilter.CursorID = last.ID
		// 最后一批发送前先释放连接，特别是单批响应无需占用连接等客户端。
		if fetch == remaining {
			if err := tx.Commit(ctx); err != nil {
				return total, err
			}
		}
		if onBatch != nil {
			if err := onBatch(UsageCSVBatch{Rows: batch, Count: count, Truncated: matches > limit}); err != nil {
				return total, err
			}
		}
		total += fetch
	}
	return total, nil
}

func (s *PostgresStore) ListUsage(ctx context.Context, filter UsageFilter) ([]UsageRecord, error) {
	cols := usageCols
	if filter.OmitPriceSnapshot {
		cols = usageColsNoPriceSnapshot
	}
	query, args := listUsageQuery(filter, int64(clampLimit(filter.Limit)), cols)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageRecord{}
	for rows.Next() {
		r, err := scanUsage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListUsageModels(ctx context.Context, filter UsageFilter) ([]string, error) {
	where, args := listUsageWhere(filter)
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT model COLLATE "C" FROM usage_records `+where+` ORDER BY 1`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *PostgresStore) AggregateUsage(ctx context.Context, filter UsageFilter) ([]UsageAggregateRow, error) {
	where, args := listUsageWhere(filter)
	rows, err := s.pool.Query(ctx, `
		SELECT
			model,
			count(*)::int AS requests,
			COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
			COALESCE(sum(output_tokens), 0)::bigint AS output_tokens,
			COALESCE(sum(cache_read_tokens), 0)::bigint AS cache_read_tokens,
			COALESCE(sum(cache_creation_tokens), 0)::bigint AS cache_creation_tokens,
			COALESCE(sum(credits_micro), 0)::bigint AS credits_micro,
			COALESCE(sum(latency_ms), 0)::bigint AS latency_ms_sum
		FROM usage_records `+where+`
		GROUP BY model
		ORDER BY credits_micro DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageAggregateRow{}
	for rows.Next() {
		var r UsageAggregateRow
		if err := rows.Scan(&r.Model, &r.Requests, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheCreationTokens, &r.CreditsMicro, &r.LatencyMsSum); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AggregateUsageCosts(ctx context.Context, filter UsageFilter) (*UsageCostSummary, error) {
	where, args := listUsageWhere(filter)
	// 单独再查总行数会把两次查询间新增的请求误算成缺失成本。保留缺失组并在同一快照计数。
	rows, err := s.pool.Query(ctx, `
		SELECT model, currency, count(*),
			COALESCE(sum(estimated_micro::bigint) FILTER (WHERE currency <> ''), 0)::bigint,
			COALESCE(sum(credits_micro), 0)::bigint,
			count(*) FILTER (WHERE usage_estimated)
		FROM (
			SELECT model, credits_micro,
				CASE WHEN price_snapshot->'cost'->>'status' = 'estimated'
					AND price_snapshot->'cost'->>'estimatedMicro' ~ '^[0-9]+$'
					THEN COALESCE(price_snapshot->'cost'->'rates'->>'currency', '') ELSE '' END AS currency,
				price_snapshot->'cost'->>'estimatedMicro' AS estimated_micro,
				price_snapshot->'cost'->>'usageEstimated' = 'true' AS usage_estimated
			FROM usage_records `+where+`
		) costs
		GROUP BY 1, 2 ORDER BY 1, 2`, args...)
	if err != nil {
		return nil, err
	}
	summary := &UsageCostSummary{Groups: []UsageCostGroup{}, Totals: []UsageCostTotal{}}
	totals := map[string]*UsageCostTotal{}
	for rows.Next() {
		var group UsageCostGroup
		if err := rows.Scan(&group.Model, &group.Currency, &group.Requests,
			&group.CostMicro, &group.ChargedMicro, &group.EstimatedUsageRequests); err != nil {
			rows.Close()
			return nil, err
		}
		if group.Currency == "" {
			summary.MissingCostRequests += group.Requests
			continue
		}
		summary.Groups = append(summary.Groups, group)
		summary.EstimatedRequests += group.Requests
		summary.EstimatedUsageRequests += group.EstimatedUsageRequests
		total := totals[group.Currency]
		if total == nil {
			total = &UsageCostTotal{Currency: group.Currency}
			totals[group.Currency] = total
		}
		total.Requests += group.Requests
		total.CostMicro += group.CostMicro
		total.ChargedMicro += group.ChargedMicro
		total.EstimatedUsageRequests += group.EstimatedUsageRequests
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, total := range totals {
		summary.Totals = append(summary.Totals, *total)
	}
	sort.SliceStable(summary.Totals, func(i, j int) bool {
		return summary.Totals[i].Currency < summary.Totals[j].Currency
	})
	return summary, nil
}

// isGlobalUsageFilter:无任何维度/游标条件时，趋势图可走小时 rollup。
func isGlobalUsageFilter(filter UsageFilter) bool {
	return filter.TeamID == "" && filter.UserID == "" && filter.Model == "" && filter.Models == nil &&
		filter.ProviderID == "" && filter.Status == "" && filter.RequestID == "" && filter.APIKeyID == "" &&
		filter.CursorCreatedAt == nil && filter.CursorID == ""
}

func usageSeriesHasWholeHourBounds(filter UsageFilter) bool {
	if filter.From != nil && !filter.From.Equal(filter.From.Truncate(time.Hour)) {
		return false
	}
	if filter.To != nil {
		// to 是闭区间；只有小时末的最后一纳秒才覆盖完整桶，整点本身仅包含下一桶的起点。
		exclusiveEnd := filter.To.Add(time.Nanosecond)
		if !exclusiveEnd.Equal(exclusiveEnd.Truncate(time.Hour)) {
			return false
		}
	}
	return true
}

const usageSeriesMetrics = `count(*), sum(input_tokens)::bigint, sum(output_tokens)::bigint,
	sum(cache_read_tokens)::bigint, sum(cache_creation_tokens)::bigint,
	sum(credits_micro)::bigint, COALESCE(sum(latency_ms), 0)::bigint`

// 整小时用 [start,end) 读汇总。直接拼接两个受限时间段，让 created_at 索引只扫描边界；
// 先读完整范围再排除中段会随窗口扩大而反复扫描历史明细。
func globalUsageSeriesQuery(filter UsageFilter, field string) (string, []any) {
	var start, end *time.Time
	if filter.From != nil {
		at := filter.From.Truncate(time.Hour)
		if !at.Equal(*filter.From) {
			at = at.Add(time.Hour)
		}
		start = &at
	}
	if filter.To != nil {
		at := filter.To.Add(time.Nanosecond).Truncate(time.Hour)
		end = &at
	}
	if start != nil && end != nil && !start.Before(*end) {
		// 区间不含完整小时，回到同一条明细查询，避免重复计算相交的首尾段。
		return "", nil
	}

	args := []any{start, end, field}
	source := `SELECT bucket_start, requests, input_tokens, output_tokens, cache_read_tokens,
			cache_creation_tokens, credits_micro, latency_ms_sum
		FROM usage_hourly_rollups
		WHERE ($1::timestamptz IS NULL OR bucket_start >= $1)
			AND ($2::timestamptz IS NULL OR bucket_start < $2)`
	if !usageSeriesHasWholeHourBounds(filter) {
		source += `
		UNION ALL
		SELECT date_trunc('hour', created_at, 'UTC'), ` + usageSeriesMetrics + `
		FROM usage_records
		WHERE (created_at >= $4::timestamptz AND created_at < $1)
			OR (created_at >= $2 AND created_at <= $5::timestamptz)
		GROUP BY 1`
		args = append(args, usageLowerBound(filter.From), filter.To)
	}
	return `SELECT date_trunc($3, bucket_start AT TIME ZONE 'Asia/Shanghai'),
			sum(requests)::bigint, sum(input_tokens)::bigint, sum(output_tokens)::bigint,
			sum(cache_read_tokens)::bigint, sum(cache_creation_tokens)::bigint,
			sum(credits_micro)::bigint, sum(latency_ms_sum)::bigint
		FROM (` + source + `) AS combined
		GROUP BY 1 ORDER BY 1`, args
}

func (s *PostgresStore) AggregateUsageSeries(ctx context.Context, filter UsageFilter, granularity UsageSeriesGranularity) ([]UsageSeriesRow, error) {
	field := "day"
	if granularity == SeriesGranularityHour {
		field = "hour"
	}
	var query string
	var args []any
	if isGlobalUsageFilter(filter) {
		query, args = globalUsageSeriesQuery(filter, field)
	}
	if query == "" {
		where, params := listUsageWhere(filter)
		query = `SELECT date_trunc($` + strconv.Itoa(len(params)+1) + `, created_at AT TIME ZONE 'Asia/Shanghai'), ` +
			usageSeriesMetrics + ` FROM usage_records ` + where + ` GROUP BY 1 ORDER BY 1`
		args = append(params, field)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageSeriesRow{}
	for rows.Next() {
		var row UsageSeriesRow
		var bucket time.Time
		if err := rows.Scan(&bucket, &row.Requests, &row.InputTokens, &row.OutputTokens,
			&row.CacheReadTokens, &row.CacheCreationTokens, &row.CreditsMicro, &row.LatencyMsSum); err != nil {
			return nil, err
		}
		row.BucketStart = bucket.Format("2006-01-02T15:04:05")
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AggregateUsageSeriesByGroup(ctx context.Context, filter UsageFilter, granularity UsageSeriesGranularity, dimension UsageSeriesGroupDimension, groupIDs []string) ([]UsageSeriesGroupRow, error) {
	if !validUsageSeriesGroup(filter, granularity, dimension) {
		return nil, ErrInvalidInput
	}
	if groupIDs != nil && len(groupIDs) == 0 {
		return []UsageSeriesGroupRow{}, nil
	}
	column, arrayType := "model", "text[]"
	switch dimension {
	case UsageSeriesGroupTeam:
		column, arrayType = "team_id", "text[]::uuid[]"
	case UsageSeriesGroupUser:
		column, arrayType = "user_id", "text[]::uuid[]"
	}
	where, args := listUsageWhere(filter)
	if groupIDs != nil {
		// 只转换输入数组，保留原 uuid 列的索引。
		args = append(args, groupIDs)
		where += fmt.Sprintf(" AND %s = ANY($%d::%s)", column, len(args), arrayType)
	}
	// 直接按时间类型分桶，只格式化分组后的结果；成员总排行无需生成每日明细。
	bucketExpr := "NULL::timestamp"
	if granularity != SeriesGranularityTotal {
		args = append(args, string(granularity))
		bucketExpr = fmt.Sprintf("date_trunc($%d, created_at AT TIME ZONE 'Asia/Shanghai')", len(args))
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+column+`::text COLLATE "C", `+bucketExpr+`, `+usageSeriesMetrics+`
		FROM usage_records `+where+`
		GROUP BY `+column+`, 2 ORDER BY 1, 2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageSeriesGroupRow{}
	for rows.Next() {
		var row UsageSeriesGroupRow
		var bucket *time.Time
		if err := rows.Scan(&row.GroupID, &bucket, &row.Requests, &row.InputTokens, &row.OutputTokens,
			&row.CacheReadTokens, &row.CacheCreationTokens, &row.CreditsMicro, &row.LatencyMsSum); err != nil {
			return nil, err
		}
		if bucket != nil {
			row.BucketStart = bucket.Format("2006-01-02T15:04:05")
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func argsList(args []any, extra ...any) []any {
	out := make([]any, 0, len(args)+len(extra))
	out = append(out, args...)
	out = append(out, extra...)
	return out
}

// ---- quota(Gateway 临界区) ----

func (s *PostgresStore) TryReserveQuota(ctx context.Context, teamID string, micro int64) (bool, error) {
	if micro < 0 || micro > maxCreditFieldMicro {
		return false, nil
	}
	creditStr := credits.FormatMicroCredits(micro)
	tag, err := s.pool.Exec(ctx, `
		UPDATE teams
		SET reserved_credits = reserved_credits + $2::numeric
		WHERE id = $1::uuid
			AND disabled_at IS NULL
			AND $2::numeric >= 0
			AND (unlimited OR (used_credits + reserved_credits < quota_credits
				AND used_credits + reserved_credits + $2::numeric <= quota_credits))`,
		teamID, creditStr)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) SettleUsage(ctx context.Context, record UsageRecord, reservedMicro int64) error {
	if record.APIKeyID != "" {
		return ErrReservationMismatch
	}
	if record.CreditsMicro < 0 || reservedMicro < 0 || reservedMicro > maxCreditFieldMicro {
		return ErrInvalidCreditCharge
	}
	if record.ID == "" {
		record.ID = newUUID()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var quota, used, teamReserved string
	var unlimited bool
	if err := tx.QueryRow(ctx, `
		SELECT quota_credits::text, used_credits::text, reserved_credits::text, unlimited
		FROM teams WHERE id = $1::uuid FOR NO KEY UPDATE`, record.TeamID).
		Scan(&quota, &used, &teamReserved, &unlimited); err != nil {
		return err
	}
	charge, capped, err := capTeamCreditCharge(used, teamReserved, quota, unlimited, reservedMicro, record.CreditsMicro)
	if err != nil {
		return err
	}
	record.CreditsMicro = charge
	if capped {
		markCreditChargeCapped(&record)
	}
	reservedCredits := credits.FormatMicroCredits(reservedMicro)
	actualCredits := credits.FormatMicroCredits(charge)
	// 扣减与结算在同一事务:更强一行的更新先做,再写 usage 账本。
	if _, err := tx.Exec(ctx, `
		UPDATE teams SET
			reserved_credits = GREATEST(reserved_credits - $2::numeric, 0),
			used_credits = used_credits + $3::numeric
		WHERE id = $1::uuid`,
		record.TeamID, reservedCredits, actualCredits); err != nil {
		return err
	}
	if err := insertUsageExec(ctx, tx, record); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if capped {
		return ErrCreditChargeCapped
	}
	return nil
}

func (s *PostgresStore) ReleaseReservation(ctx context.Context, teamID string, micro int64) error {
	if micro < 0 || micro > maxCreditFieldMicro {
		return ErrInvalidCreditCharge
	}
	creditStr := credits.FormatMicroCredits(micro)
	_, err := s.pool.Exec(ctx, `
		UPDATE teams SET reserved_credits = GREATEST(reserved_credits - $2::numeric, 0) WHERE id = $1::uuid`,
		teamID, creditStr)
	return err
}
