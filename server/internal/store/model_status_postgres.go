package store

import (
	"context"
	"fmt"
	"time"
)

// AggregateModelStatus 按 (模型[, 渠道], 时间桶) 聚合真实请求的成功/失败与成功请求延迟分位。
//
// 口径：
//   - 只看 status IN ('ok','error')；'aborted' 是客户端主动中断，不进分母；
//   - status='error' 且 error_type 属于 modelStatusExcludedErrorTypes 的行整体剔除；
//   - 桶起点用 date_bin 对齐 Unix epoch，返回 UTC 时间，不做上海墙钟换算；
//   - 延迟分位只统计 status='ok' 且 latency_ms 非空的行。
//
// 查询靠 usage_records_created_at_id_idx (created_at DESC, id DESC) 做时间范围裁剪，无需新增索引
// （0002 迁移已用它替换旧的 usage_records_created_at_idx）：
// 调用方有 30 秒进程内缓存；root 视图每个窗口要做模型级与渠道级两次聚合，
// 7 天窗口会扫描范围内全部行，靠缓存把压力限制在每 30 秒每个缓存键一次。
func (s *PostgresStore) AggregateModelStatus(ctx context.Context, filter ModelStatusFilter) ([]ModelStatusBucket, error) {
	bucketMinutes := clampModelStatusBucketMinutes(filter.BucketMinutes)
	interval := fmt.Sprintf("%d minutes", bucketMinutes)

	var since, until any
	if !filter.Since.IsZero() {
		since = filter.Since.UTC()
	}
	if !filter.Until.IsZero() {
		until = filter.Until.UTC()
	}
	modelIDs := filter.ModelIDs
	if modelIDs == nil {
		modelIDs = []string{}
	}

	providerExpr := `''::text`
	if filter.ByProvider {
		providerExpr = `COALESCE(provider_id::text, '')`
	}
	rows, err := s.pool.Query(ctx, `
		SELECT
			model,
			`+providerExpr+` AS provider_key,
			date_bin($1::interval, created_at, '1970-01-01 00:00:00+00'::timestamptz) AS bucket_start,
			count(*) FILTER (WHERE status = 'ok')::bigint,
			count(*) FILTER (WHERE status = 'error')::bigint,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE status = 'ok' AND latency_ms IS NOT NULL),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE status = 'ok' AND latency_ms IS NOT NULL)
		FROM usage_records
		WHERE ($2::timestamptz IS NULL OR created_at >= $2::timestamptz)
		  AND ($3::timestamptz IS NULL OR created_at < $3::timestamptz)
		  AND status IN ('ok', 'error')
		  AND (status = 'ok' OR COALESCE(error_type, '') <> ALL($4::text[]))
		  AND (cardinality($5::text[]) = 0 OR model = ANY($5::text[]))
		GROUP BY model, provider_key, bucket_start
		ORDER BY bucket_start ASC, model ASC, provider_key ASC`,
		interval, since, until, modelStatusExcludedErrorTypes, modelIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelStatusBucket{}
	for rows.Next() {
		var row ModelStatusBucket
		var start time.Time
		if err := rows.Scan(&row.ModelID, &row.ProviderID, &start, &row.Success, &row.Errors, &row.P50LatencyMs, &row.P95LatencyMs); err != nil {
			return nil, err
		}
		row.BucketStart = start.UTC()
		out = append(out, row)
	}
	return out, rows.Err()
}
