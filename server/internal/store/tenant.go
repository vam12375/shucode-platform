package store

import (
	"fmt"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/credits"
)

// Canvas 媒体限制上限。报价以 1e-8 credit 为单位，100 万 credit = 1e14；
// 次数与并发是纯计数，不随 credit 精度缩放。数据库列约束（0038/0045）与此保持一致。
const (
	CanvasMaxQuoteMicro int64 = 100_000_000_000_000
	CanvasMaxCountLimit int64 = 1_000_000_000_000
)

func copyTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func copyInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func normalizeBudget(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	micro, err := credits.ParseCreditsToMicro(value)
	if err != nil || micro < 0 {
		return "", fmt.Errorf("预算必须是非负金额")
	}
	return credits.FormatMicroCredits(micro), nil
}

func normalizeTeamPolicy(record TeamPolicyRecord) (TeamPolicyRecord, error) {
	var err error
	record.DailyBudgetCredits, err = normalizeBudget(record.DailyBudgetCredits)
	if err != nil {
		return record, err
	}
	record.MonthlyBudgetCredits, err = normalizeBudget(record.MonthlyBudgetCredits)
	if err != nil {
		return record, err
	}
	if record.BudgetAlertPercent == 0 {
		record.BudgetAlertPercent = 80
	}
	if record.BudgetAlertPercent < 1 || record.BudgetAlertPercent > 100 {
		return record, fmt.Errorf("预算提醒比例必须在 1 到 100 之间")
	}
	for _, limit := range []int64{record.RPMLimit, record.TPMLimit, record.ConcurrencyLimit} {
		if limit < 0 || limit > 1_000_000 {
			return record, fmt.Errorf("团队流控必须在 0 到 1000000 之间，0 表示继承平台上限")
		}
	}
	record.AllowedModelIDs = append([]string{}, record.AllowedModelIDs...)
	record.UpdatedAt = time.Now()
	return record, nil
}

func IsCanvasToolOperation(operation CanvasToolOperation) bool {
	for _, allowed := range canvasToolOperations {
		if operation == allowed {
			return true
		}
	}
	return false
}

func cloneCanvasToolPolicy(record CanvasToolPolicyRecord) CanvasToolPolicyRecord {
	record.AllowedOperations = append([]CanvasToolOperation{}, record.AllowedOperations...)
	record.MaxMediaQuoteMicroPerOperation = copyInt64(record.MaxMediaQuoteMicroPerOperation)
	record.MaxMediaOperationsPerDay = copyInt64(record.MaxMediaOperationsPerDay)
	record.MaxConcurrentMediaOperations = copyInt64(record.MaxConcurrentMediaOperations)
	return record
}

func normalizeCanvasToolPolicy(record CanvasToolPolicyRecord) (CanvasToolPolicyRecord, error) {
	if record.Revision < 0 {
		return record, fmt.Errorf("Canvas 策略版本非法")
	}
	if len(record.AllowedOperations) > len(canvasToolOperations) {
		return record, fmt.Errorf("Canvas 操作白名单数量超限")
	}
	seen := make(map[CanvasToolOperation]struct{}, len(record.AllowedOperations))
	for _, operation := range record.AllowedOperations {
		if !IsCanvasToolOperation(operation) {
			return record, fmt.Errorf("Canvas 操作白名单包含未知操作")
		}
		if _, exists := seen[operation]; exists {
			return record, fmt.Errorf("Canvas 操作白名单不能重复")
		}
		seen[operation] = struct{}{}
	}
	// 根因：credit 精度扩到 8 位后报价上限的单位缩小为 1e-8 credit，同一 100 万 credit 对应 1e14；
	// 次数/并发是纯计数，不随精度缩放，仍保持 1e12 上限，与 0038/0045 的列约束一致。
	for _, limit := range []struct {
		value *int64
		max   int64
	}{
		{record.MaxMediaQuoteMicroPerOperation, CanvasMaxQuoteMicro},
		{record.MaxMediaOperationsPerDay, CanvasMaxCountLimit},
		{record.MaxConcurrentMediaOperations, CanvasMaxCountLimit},
	} {
		if limit.value != nil && (*limit.value < 0 || *limit.value > limit.max) {
			return record, fmt.Errorf("Canvas 媒体限制超出允许范围（报价 0 到 %d，次数与并发 0 到 %d）", CanvasMaxQuoteMicro, CanvasMaxCountLimit)
		}
	}
	record = cloneCanvasToolPolicy(record)
	// 安全策略不能由团队设置放宽；字段固定为 true 供管理界面明确展示。
	record.RequireStructureConfirmation = true
	record.RequireMediaConfirmation = true
	return record, nil
}

func budgetAllows(limit string, spent, requested int64) (bool, error) {
	if requested < 0 {
		return false, nil
	}
	if limit == "" {
		return true, nil
	}
	micro, err := credits.ParseCreditsToMicro(limit)
	if err != nil {
		return false, err
	}
	// 显式零预算表示暂停使用，即使零价模型的预留金额为零也不放行。
	return micro > 0 && requested <= micro && spent <= micro-requested, nil
}

func postpaidBudgetAllows(limit string, spent, requested int64) (bool, error) {
	allowed, err := budgetAllows(limit, spent, requested)
	if err != nil || !allowed || limit == "" {
		return allowed, err
	}
	micro, err := credits.ParseCreditsToMicro(limit)
	// 未知价格以零准入时也必须还有预算，已耗尽预算不能继续调用供应商。
	return spent < micro, err
}

// 与趋势图统一按上海自然日/月，不能沿用 UTC 日界来执行团队预算。
func budgetWindow(at time.Time) (time.Time, time.Time, time.Time, time.Time) {
	zone := time.FixedZone("Asia/Shanghai", 8*60*60)
	local := at.In(zone)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone)
	return day, day.AddDate(0, 0, 1), month, month.AddDate(0, 1, 0)
}

func TeamModelAllowed(policy *TeamPolicyRecord, modelID string) bool {
	if policy == nil || len(policy.AllowedModelIDs) == 0 {
		return true
	}
	for _, allowed := range policy.AllowedModelIDs {
		if allowed == modelID {
			return true
		}
	}
	return false
}

func addBudgetSpent(total, value int64) int64 {
	const maxMicro = int64(^uint64(0) >> 1)
	if value > 0 && total > maxMicro-value {
		return maxMicro
	}
	return total + value
}
