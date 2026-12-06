package store

import "time"

// ModelStatusFilter 描述「模型状态」被动监控的聚合范围。
// 只读取真实请求落下的 usage_records，不做任何主动探测。
type ModelStatusFilter struct {
	// Since 含、Until 不含（左闭右开）；零值表示该侧不设界。
	Since, Until time.Time
	// BucketMinutes 为桶宽（分钟），按 epoch 对齐；越界时收敛到 [1, 1440]。
	BucketMinutes int64
	// ByProvider=true 时额外按 provider_id 分组；否则 ProviderID 恒为空。
	ByProvider bool
	// ModelIDs 为空表示不过滤模型。
	ModelIDs []string
	// 团队和用户过滤独立生效，空值表示不限制对应维度。
	TeamID, UserID string
}

// ModelStatusBucket 是一个 (模型[, 渠道], 时间桶) 的聚合结果；空桶不返回。
type ModelStatusBucket struct {
	ModelID string
	// ProviderID 仅 ByProvider=true 时填充；usage 行没有渠道归属（NULL）时为空串。
	ProviderID string
	// BucketStart 为 UTC 桶起点，按 Unix epoch 对齐（与 date_bin 同口径）。
	BucketStart time.Time
	// Success/Errors 分别对应 status='ok' / 计入渠道健康的 status='error'；
	// 'aborted'（客户端主动中断）与被排除的错误类型都不进入分母。
	Success, Errors int64
	// 仅统计 status='ok' 且 latency_ms 非空的记录；无样本为 nil。
	P50LatencyMs, P95LatencyMs *float64
}

// modelStatusExcludedErrorTypes 列出「不代表渠道健康」的 error_type，它们既不计成功也不计失败。
//
// 依据（逐一核对 gwapp 写入 usage_records.error_type 的全部取值）：
//   - 额度/鉴权/限流等准入拒绝发生在 AdmitUsage 与鉴权阶段，不会落 usage 行，因此无需在此排除；
//   - upstream_<HTTP 状态码>：400/413/415/422 属于请求体/参数/载荷类错误，由调用方请求内容引起，
//     与渠道可用性无关；401/403（渠道密钥失效）、404、408、429（渠道限流/容量）与 5xx 仍属渠道问题，保持计入；
//     这与网关熔断只统计 5xx/401/403 的口径同向，但 429/404 对「用户可用性」有影响，故这里不排除；
//   - empty_result：DeepSeek 工具返回了合法但为空的结果，是内容层面的空，不是渠道故障；
//   - background_cancelled / background_canceled：后台生成任务只有在调用方发起 DELETE 并确认上游取消后
//     才会以该终态落账（见 gwapp handleBackgroundResponseProxy），是调用方动作，与渠道健康无关。
//
// 无法确定归属的类型一律保持计入，宁可偏严也不掩盖故障：
// usage_missing、usage_invalid、upstream_body_failure、upstream_timeout、upstream_idle_timeout、
// upstream_stream_failure、upstream_error、request_lifetime_timeout、invalid_response、upstream_unavailable、
// background_failed、background_incomplete、background_usage_*、background_submission_unknown。
var modelStatusExcludedErrorTypes = []string{
	"upstream_400",
	"upstream_413",
	"upstream_415",
	"upstream_422",
	"empty_result",
	"background_cancelled",
	"background_canceled",
}

// modelStatusErrorExcluded 供内存实现判断；Postgres 实现使用同一份列表，保证两边同语义。
func modelStatusErrorExcluded(errorType string) bool {
	for _, excluded := range modelStatusExcludedErrorTypes {
		if errorType == excluded {
			return true
		}
	}
	return false
}

// clampModelStatusBucketMinutes 把桶宽收敛到合法范围，两个实现共用。
func clampModelStatusBucketMinutes(minutes int64) int64 {
	if minutes < 1 {
		return 5
	}
	if minutes > 1440 {
		return 1440
	}
	return minutes
}
