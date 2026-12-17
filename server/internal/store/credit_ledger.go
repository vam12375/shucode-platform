package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/vam12375/shucode-platform/server/internal/credits"
)

const creditLedgerDefaultLimit int64 = 50
const creditLedgerMaxLimit int64 = 100

func normalizeCreditLedgerFilter(filter CreditLedgerFilter) (CreditLedgerFilter, error) {
	if !canonicalUUID(filter.TeamID) || (filter.UsageUserID != "" && !canonicalUUID(filter.UsageUserID)) {
		return filter, ErrInvalidInput
	}
	if (filter.CursorCreatedAt == nil) != (filter.CursorSource == "" && filter.CursorID == "") {
		return filter, ErrInvalidInput
	}
	if filter.CursorCreatedAt != nil &&
		((filter.CursorSource != "usage" && filter.CursorSource != "quota") || !canonicalUUID(filter.CursorID)) {
		return filter, ErrInvalidInput
	}
	if filter.From != nil && filter.To != nil && filter.From.After(*filter.To) {
		return filter, ErrInvalidInput
	}
	if filter.Limit <= 0 {
		filter.Limit = creditLedgerDefaultLimit
	}
	if filter.Limit > creditLedgerMaxLimit {
		filter.Limit = creditLedgerMaxLimit
	}
	return filter, nil
}

func ledgerItemOlder(a, b CreditLedgerItem) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	return a.ID < b.ID
}

func ledgerItemBeforeCursor(item CreditLedgerItem, filter CreditLedgerFilter) bool {
	if filter.CursorCreatedAt == nil {
		return true
	}
	cursor := CreditLedgerItem{CreatedAt: *filter.CursorCreatedAt, Source: filter.CursorSource, ID: filter.CursorID}
	return ledgerItemOlder(item, cursor)
}

func (s *memoryStore) ListCreditLedger(_ context.Context, rawFilter CreditLedgerFilter) (CreditLedgerPage, error) {
	filter, err := normalizeCreditLedgerFilter(rawFilter)
	if err != nil {
		return CreditLedgerPage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	type candidate struct {
		item     CreditLedgerItem
		usageIdx int
		actorID  string
	}
	in, out, net := new(big.Int), new(big.Int), new(big.Int)
	var count int64
	addSummary := func(deltaMicro int64) {
		delta := big.NewInt(deltaMicro)
		net.Add(net, delta)
		if deltaMicro > 0 {
			in.Add(in, delta)
		} else if deltaMicro < 0 {
			out.Sub(out, delta)
		}
		count++
	}

	candidates := make([]candidate, 0)
	for idx, usage := range s.usage {
		// 封顶结算会标记请求失败但仍实际扣费；流水按非零实扣筛选，不能按请求成功状态漏账。
		if usage.TeamID != filter.TeamID || usage.CreditsMicro <= 0 ||
			(filter.UsageUserID != "" && usage.UserID != filter.UsageUserID) ||
			(filter.From != nil && usage.CreatedAt.Before(*filter.From)) ||
			(filter.To != nil && usage.CreatedAt.After(*filter.To)) {
			continue
		}
		delta := -usage.CreditsMicro
		addSummary(delta)
		item := CreditLedgerItem{Source: "usage", ID: usage.ID, CreatedAt: usage.CreatedAt, DeltaMicro: delta}
		if ledgerItemBeforeCursor(item, filter) {
			candidates = append(candidates, candidate{item: item, usageIdx: idx, actorID: usage.UserID})
		}
	}
	for _, adjustment := range s.quotaAdjusts {
		if adjustment.TeamID != filter.TeamID ||
			(filter.From != nil && adjustment.CreatedAt.Before(*filter.From)) ||
			(filter.To != nil && adjustment.CreatedAt.After(*filter.To)) {
			continue
		}
		oldQuota, oldErr := credits.ParseCreditsToMicro(adjustment.OldQuotaCredits)
		newQuota, newErr := credits.ParseCreditsToMicro(adjustment.NewQuotaCredits)
		if oldErr != nil || newErr != nil {
			return CreditLedgerPage{}, ErrInvalidInput
		}
		delta := newQuota - oldQuota
		if delta == 0 {
			continue
		}
		addSummary(delta)
		item := CreditLedgerItem{Source: "quota", ID: adjustment.ID, CreatedAt: adjustment.CreatedAt, QuotaAction: adjustment.Action, DeltaMicro: delta}
		if ledgerItemBeforeCursor(item, filter) {
			candidates = append(candidates, candidate{item: item, usageIdx: -1, actorID: adjustment.ActorUserID})
		}
	}

	summary := CreditLedgerSummary{
		TotalCreditsInMicro:  in.String(),
		TotalCreditsOutMicro: out.String(),
		NetCreditsMicro:      net.String(),
		EntryCount:           count,
	}
	sort.Slice(candidates, func(i, j int) bool { return ledgerItemOlder(candidates[j].item, candidates[i].item) })
	hasMore := len(candidates) > int(filter.Limit)
	if hasMore {
		candidates = candidates[:filter.Limit]
	}
	// 仅对截断后的当前页行执行深拷贝与用户名称填充，避免对全历史逐条 cloneUsage。
	page := make([]CreditLedgerItem, len(candidates))
	for i, c := range candidates {
		item := c.item
		if c.actorID != "" {
			if user, ok := s.users[c.actorID]; ok {
				name := user.DisplayName
				item.ActorName = &name
			}
		}
		if c.usageIdx >= 0 {
			usageCopy := cloneUsage(s.usage[c.usageIdx])
			item.Usage = &usageCopy
		}
		page[i] = item
	}
	return CreditLedgerPage{Items: page, HasMore: hasMore, Summary: summary}, nil
}

func (s *PostgresStore) ListCreditLedger(ctx context.Context, rawFilter CreditLedgerFilter) (CreditLedgerPage, error) {
	filter, err := normalizeCreditLedgerFilter(rawFilter)
	if err != nil {
		return CreditLedgerPage{}, err
	}
	// 使用只读可重复读事务拆分双引用 CTE：
	// 1) summary 直接汇总基表（不 JOIN users、不物化明细）；
	// 2) page 将游标与 LIMIT 下推至两张基表各自走时间索引，仅对最终 <= limit+1 行 JOIN users 与直扫 usage 列（去除 jsonb_build_object 编解码）。
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return CreditLedgerPage{}, err
	}
	defer tx.Rollback(ctx)

	// 1. 汇总查询（不受游标影响，且保持 numeric 汇总以防超大值溢出 int64）。
	var (
		sumArgs    = []any{filter.TeamID}
		usageConds = []string{"u.team_id=$1::uuid", "u.credits_micro > 0"}
		quotaConds = []string{"q.team_id=$1::uuid", "q.new_quota_credits <> q.old_quota_credits"}
	)
	if filter.UsageUserID != "" {
		sumArgs = append(sumArgs, filter.UsageUserID)
		usageConds = append(usageConds, "u.user_id=$"+strconv.Itoa(len(sumArgs))+"::uuid")
	}
	if filter.From != nil {
		sumArgs = append(sumArgs, *filter.From)
		p := "$" + strconv.Itoa(len(sumArgs)) + "::timestamptz"
		usageConds = append(usageConds, "u.created_at >= "+p)
		quotaConds = append(quotaConds, "q.created_at >= "+p)
	}
	if filter.To != nil {
		sumArgs = append(sumArgs, *filter.To)
		p := "$" + strconv.Itoa(len(sumArgs)) + "::timestamptz"
		usageConds = append(usageConds, "u.created_at <= "+p)
		quotaConds = append(quotaConds, "q.created_at <= "+p)
	}
	summarySQL := `
WITH u_sum AS (
	SELECT COALESCE(sum(u.credits_micro::numeric), 0) AS out_micro, count(*)::bigint AS cnt
	FROM usage_records u
	WHERE ` + strings.Join(usageConds, " AND ") + `
), q_sum AS (
	SELECT
		COALESCE(sum(((q.new_quota_credits - q.old_quota_credits) * 100000000)::numeric) FILTER (WHERE q.new_quota_credits > q.old_quota_credits), 0) AS in_micro,
		COALESCE(sum(((q.old_quota_credits - q.new_quota_credits) * 100000000)::numeric) FILTER (WHERE q.new_quota_credits < q.old_quota_credits), 0) AS out_micro,
		count(*)::bigint AS cnt
	FROM team_quota_adjustments q
	WHERE ` + strings.Join(quotaConds, " AND ") + `
)
SELECT
	trunc(q_sum.in_micro)::text,
	trunc(u_sum.out_micro + q_sum.out_micro)::text,
	trunc(q_sum.in_micro - u_sum.out_micro - q_sum.out_micro)::text,
	(u_sum.cnt + q_sum.cnt)::bigint
FROM u_sum CROSS JOIN q_sum`

	page := CreditLedgerPage{Items: []CreditLedgerItem{}}
	if err := tx.QueryRow(ctx, summarySQL, sumArgs...).Scan(
		&page.Summary.TotalCreditsInMicro,
		&page.Summary.TotalCreditsOutMicro,
		&page.Summary.NetCreditsMicro,
		&page.Summary.EntryCount,
	); err != nil {
		return CreditLedgerPage{}, err
	}

	// 2. 分页查询：按 'usage' COLLATE "C" > 'quota' COLLATE "C" 将游标条件精确下推到各自基表。
	var (
		pageArgs       = []any{filter.TeamID}
		pageUsageConds = []string{"u.team_id=$1::uuid", "u.credits_micro > 0"}
		pageQuotaConds = []string{"q.team_id=$1::uuid", "q.new_quota_credits <> q.old_quota_credits"}
	)
	if filter.UsageUserID != "" {
		pageArgs = append(pageArgs, filter.UsageUserID)
		pageUsageConds = append(pageUsageConds, "u.user_id=$"+strconv.Itoa(len(pageArgs))+"::uuid")
	}
	if filter.From != nil {
		pageArgs = append(pageArgs, *filter.From)
		p := "$" + strconv.Itoa(len(pageArgs)) + "::timestamptz"
		pageUsageConds = append(pageUsageConds, "u.created_at >= "+p)
		pageQuotaConds = append(pageQuotaConds, "q.created_at >= "+p)
	}
	if filter.To != nil {
		pageArgs = append(pageArgs, *filter.To)
		p := "$" + strconv.Itoa(len(pageArgs)) + "::timestamptz"
		pageUsageConds = append(pageUsageConds, "u.created_at <= "+p)
		pageQuotaConds = append(pageQuotaConds, "q.created_at <= "+p)
	}
	if filter.CursorCreatedAt != nil {
		pageArgs = append(pageArgs, *filter.CursorCreatedAt, filter.CursorID)
		tParam := "$" + strconv.Itoa(len(pageArgs)-1) + "::timestamptz"
		idParam := "$" + strconv.Itoa(len(pageArgs)) + "::uuid"
		if filter.CursorSource == "usage" {
			// 'usage' > 'quota'：同时间 quota 严格更小，因此 quota 允许 <= tParam。
			pageUsageConds = append(pageUsageConds, "(u.created_at, u.id) < ("+tParam+", "+idParam+")")
			pageQuotaConds = append(pageQuotaConds, "q.created_at <= "+tParam)
		} else {
			// 游标在 quota：同时间 usage 严格更大，因此 usage 必须 < tParam。
			pageUsageConds = append(pageUsageConds, "u.created_at < "+tParam)
			pageQuotaConds = append(pageQuotaConds, "(q.created_at, q.id) < ("+tParam+", "+idParam+")")
		}
	}
	pageArgs = append(pageArgs, filter.Limit+1)
	limitParam := "$" + strconv.Itoa(len(pageArgs))

	// 与内存实现一致：credit_charge_capped 等失败请求也可能已实扣，不能用 status 排除已发生的点数变化。
	pageSQL := `
WITH page_candidates AS (
	(SELECT 'usage'::text COLLATE "C" AS source, u.id AS row_id, u.created_at,
		(-u.credits_micro::numeric) AS delta_micro, NULL::text AS quota_action, u.user_id AS actor_id
	FROM usage_records u
	WHERE ` + strings.Join(pageUsageConds, " AND ") + `
	ORDER BY u.created_at DESC, u.id DESC
	LIMIT ` + limitParam + `)
	UNION ALL
	(SELECT 'quota'::text COLLATE "C" AS source, q.id AS row_id, q.created_at,
		((q.new_quota_credits - q.old_quota_credits) * 100000000)::numeric AS delta_micro,
		q.action AS quota_action, q.actor_user_id AS actor_id
	FROM team_quota_adjustments q
	WHERE ` + strings.Join(pageQuotaConds, " AND ") + `
	ORDER BY q.created_at DESC, q.id DESC
	LIMIT ` + limitParam + `)
), page AS (
	SELECT source, row_id, created_at, delta_micro, quota_action, actor_id
	FROM page_candidates
	ORDER BY created_at DESC, source COLLATE "C" DESC, row_id DESC
	LIMIT ` + limitParam + `
)
SELECT page.source, page.row_id::text, page.created_at, trunc(page.delta_micro)::text,
	page.quota_action, actor.display_name,
	u.id::text, u.request_id, u.user_id::text, u.team_id::text,
	u.billing_binding_id::text, u.device_token_id::text, u.model, u.upstream_model,
	u.reasoning_effort, u.reasoning_budget_tokens, u.input_tokens, u.output_tokens,
	u.cache_read_tokens, u.cache_creation_tokens, u.credits_micro, u.price_snapshot,
	u.status, u.error_type, u.client_ip, u.latency_ms, u.provider_id::text, u.created_at,
	u.api_key_id::text
FROM page
LEFT JOIN users actor ON actor.id = page.actor_id
LEFT JOIN usage_records u ON page.source = 'usage' AND u.id = page.row_id
ORDER BY page.created_at DESC, page.source COLLATE "C" DESC, page.row_id DESC`

	rows, err := tx.Query(ctx, pageSQL, pageArgs...)
	if err != nil {
		return CreditLedgerPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			source, id, deltaText                   string
			createdAt                               time.Time
			quotaAction, actorName                  *string
			usageID, requestID, userID, teamID      *string
			billingBindingID, deviceTokenID         *string
			model, upstreamModel, reasoningEffort   *string
			reasoningBudgetTokens                   *int64
			inputTokens, outputTokens               *int64
			cacheReadTokens, cacheCreationTokens    *int64
			creditsMicro                            *int64
			priceSnapshot                           []byte
			status, errorType, clientIP, providerID *string
			latencyMs                               *int64
			usageCreatedAt                          *time.Time
			apiKeyID                                *string
		)
		if err := rows.Scan(
			&source, &id, &createdAt, &deltaText, &quotaAction, &actorName,
			&usageID, &requestID, &userID, &teamID,
			&billingBindingID, &deviceTokenID, &model, &upstreamModel,
			&reasoningEffort, &reasoningBudgetTokens, &inputTokens, &outputTokens,
			&cacheReadTokens, &cacheCreationTokens, &creditsMicro, &priceSnapshot,
			&status, &errorType, &clientIP, &latencyMs, &providerID, &usageCreatedAt,
			&apiKeyID,
		); err != nil {
			return CreditLedgerPage{}, err
		}
		delta, err := strconv.ParseInt(deltaText, 10, 64)
		if err != nil {
			return CreditLedgerPage{}, fmt.Errorf("credit ledger delta out of range: %w", err)
		}
		item := CreditLedgerItem{Source: source, ID: id, CreatedAt: createdAt, QuotaAction: derefString2(quotaAction), DeltaMicro: delta}
		if actorName != nil {
			name := *actorName
			item.ActorName = &name
		}
		if usageID != nil {
			usage := UsageRecord{
				ID:                    *usageID,
				RequestID:             derefString2(requestID),
				UserID:                derefString2(userID),
				TeamID:                derefString2(teamID),
				BillingBindingID:      derefString2(billingBindingID),
				DeviceTokenID:         derefString2(deviceTokenID),
				Model:                 derefString2(model),
				UpstreamModel:         derefString2(upstreamModel),
				ReasoningEffort:       derefString2(reasoningEffort),
				ReasoningBudgetTokens: reasoningBudgetTokens,
				InputTokens:           derefInt64(inputTokens),
				OutputTokens:          derefInt64(outputTokens),
				CacheReadTokens:       derefInt64(cacheReadTokens),
				CacheCreationTokens:   derefInt64(cacheCreationTokens),
				CreditsMicro:          derefInt64(creditsMicro),
				Status:                UsageStatus(derefString2(status)),
				ErrorType:             derefString2(errorType),
				ClientIP:              derefString2(clientIP),
				LatencyMs:             latencyMs,
				ProviderID:            derefString2(providerID),
				APIKeyID:              derefString2(apiKeyID),
			}
			if usageCreatedAt != nil {
				usage.CreatedAt = *usageCreatedAt
			}
			if len(priceSnapshot) > 0 {
				if err := json.Unmarshal(priceSnapshot, &usage.PriceSnapshot); err != nil {
					return CreditLedgerPage{}, err
				}
			}
			item.Usage = &usage
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return CreditLedgerPage{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CreditLedgerPage{}, err
	}
	if int64(len(page.Items)) > filter.Limit {
		page.HasMore = true
		page.Items = page.Items[:filter.Limit]
	}
	return page, nil
}
