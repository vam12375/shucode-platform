package store

import (
	"context"
	"sort"
	"time"
)

// AggregateModelStatus 的内存实现，与 Postgres 同口径：
// 仅 ok/error、剔除被排除的错误类型、按 Unix epoch 对齐的 UTC 桶、延迟只取 ok。
// 结果是全新分配的副本，不与内部 usage 切片共享任何引用。
func (s *memoryStore) AggregateModelStatus(_ context.Context, filter ModelStatusFilter) ([]ModelStatusBucket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	bucketSeconds := clampModelStatusBucketMinutes(filter.BucketMinutes) * 60
	var wanted map[string]struct{}
	if len(filter.ModelIDs) > 0 {
		wanted = make(map[string]struct{}, len(filter.ModelIDs))
		for _, id := range filter.ModelIDs {
			wanted[id] = struct{}{}
		}
	}

	type key struct {
		model, provider string
		bucket          int64
	}
	type acc struct {
		success, errors int64
		latencies       []float64
	}
	groups := map[key]*acc{}
	for i := range s.usage {
		record := &s.usage[i]
		if (filter.TeamID != "" && record.TeamID != filter.TeamID) ||
			(filter.UserID != "" && record.UserID != filter.UserID) {
			continue
		}
		if record.Status != UsageStatusOk && record.Status != UsageStatusError {
			continue
		}
		if record.Status == UsageStatusError && modelStatusErrorExcluded(record.ErrorType) {
			continue
		}
		if !filter.Since.IsZero() && record.CreatedAt.Before(filter.Since) {
			continue
		}
		if !filter.Until.IsZero() && !record.CreatedAt.Before(filter.Until) {
			continue
		}
		if wanted != nil {
			if _, ok := wanted[record.Model]; !ok {
				continue
			}
		}
		// 显式用 Unix 秒做整除，避免 time.Truncate 以公元 1 年为原点导致与 date_bin 的 epoch 原点错位。
		unix := record.CreatedAt.Unix()
		bucket := unix - ((unix%bucketSeconds)+bucketSeconds)%bucketSeconds
		k := key{model: record.Model, bucket: bucket}
		if filter.ByProvider {
			k.provider = record.ProviderID
		}
		row := groups[k]
		if row == nil {
			row = &acc{}
			groups[k] = row
		}
		if record.Status == UsageStatusOk {
			row.success++
			if record.LatencyMs != nil {
				row.latencies = append(row.latencies, float64(*record.LatencyMs))
			}
		} else {
			row.errors++
		}
	}

	out := make([]ModelStatusBucket, 0, len(groups))
	for k, row := range groups {
		sort.Float64s(row.latencies)
		out = append(out, ModelStatusBucket{
			ModelID: k.model, ProviderID: k.provider,
			BucketStart: time.Unix(k.bucket, 0).UTC(),
			Success:     row.success, Errors: row.errors,
			P50LatencyMs: percentileCont(row.latencies, 0.50),
			P95LatencyMs: percentileCont(row.latencies, 0.95),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].BucketStart.Equal(out[j].BucketStart) {
			return out[i].BucketStart.Before(out[j].BucketStart)
		}
		if out[i].ModelID != out[j].ModelID {
			return out[i].ModelID < out[j].ModelID
		}
		return out[i].ProviderID < out[j].ProviderID
	})
	return out, nil
}
