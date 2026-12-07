package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ProviderError 只保存可公开的供应商错误码；原 message 可能含素材地址和凭据，不能进入任务投影。
type ProviderError struct {
	Code     string `json:"code"`
	Category string `json:"category,omitempty"`
}

type providerErrorResponse struct {
	Code       string
	Message    string
	Response   string
	Diagnostic ProviderDiagnostic
}

func (e *providerErrorResponse) UnmarshalJSON(raw []byte) error {
	// 错误对象缺失或畸形不能吞掉 failed 终态；公开仅用code，脱敏原文另供root诊断。
	e.Code = ""
	e.Message = ""
	e.Response = diagnosticJSON(raw)
	var unstructured string
	if json.Unmarshal(raw, &unstructured) == nil {
		e.Message = diagnosticText(unstructured)
	}
	var response struct {
		Code    json.RawMessage `json:"code"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(raw, &response) == nil {
		_ = json.Unmarshal(response.Code, &e.Code)
		_ = json.Unmarshal(response.Message, &e.Message)
		e.Message = diagnosticText(e.Message)
	}
	return nil
}

// PublicProviderError 供管理列表复用公开错误码分类，避免维护第二套分类真相。
func PublicProviderError(code string) *ProviderError { return sanitizeProviderError(code) }

func sanitizeProviderError(code string) *ProviderError {
	if len(code) == 0 || len(code) > 128 {
		return nil
	}
	for _, ch := range code {
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '.' || ch == ':' || ch == '-' {
			continue
		}
		return nil
	}
	category := ""
	// 只按已知 code 精确分类；未知 code 保留以便核对，不能从供应商原文猜测失败原因。
	switch code {
	// Ark 会在基础码后追加子码：.PolicyViolation 表示版权/知名 IP 限制，
	// .PrivacyInformation 表示疑似真人肖像。两者都属于内容审核，复用既有分类保持客户端枚举不变。
	case "InputTextSensitiveContentDetected", "InputImageSensitiveContentDetected", "InputVideoSensitiveContentDetected", "OutputTextSensitiveContentDetected", "OutputImageSensitiveContentDetected", "OutputVideoSensitiveContentDetected",
		"InputTextSensitiveContentDetected.PolicyViolation", "InputImageSensitiveContentDetected.PolicyViolation", "InputVideoSensitiveContentDetected.PolicyViolation", "OutputTextSensitiveContentDetected.PolicyViolation", "OutputImageSensitiveContentDetected.PolicyViolation", "OutputVideoSensitiveContentDetected.PolicyViolation",
		"InputTextSensitiveContentDetected.PrivacyInformation", "InputImageSensitiveContentDetected.PrivacyInformation", "InputVideoSensitiveContentDetected.PrivacyInformation", "OutputTextSensitiveContentDetected.PrivacyInformation", "OutputImageSensitiveContentDetected.PrivacyInformation", "OutputVideoSensitiveContentDetected.PrivacyInformation":
		category = "content_policy"
	case "InvalidParameter", "MissingParameter", "InvalidParameter.Unsupported", "InvalidParameter.NotFound":
		category = "invalid_input"
	case "AuthenticationError", "InvalidAccessKey", "AccessDenied":
		category = "authentication"
	case "ModelNotOpen":
		// 火山官方错误码指明上游账号未开通模型；复用授权分类，避免新增枚举破坏旧客户端严格校验。
		category = "authentication"
	case "QuotaExceeded", "AccountOverdue", "10005":
		// TokenEasy 的 10005 表示供应商租户余额不足，归入现有上游配额分类。
		category = "quota"
	case "RateLimitExceeded":
		category = "rate_limit"
	case "InternalError", "ServiceUnavailable":
		category = "service_unavailable"
	}
	return &ProviderError{Code: code, Category: category}
}

type providerHTTPError struct {
	status       int
	diagnostic   ProviderDiagnostic
	detail       *ProviderError
	retryAfterAt time.Time
}

func (e *providerHTTPError) Error() string {
	// admission 仍依据稳定 HTTP 业务码区分明确拒绝与未知受理，不能拼入供应商正文改变分类。
	return fmt.Sprintf("provider_http_%d", e.status)
}

func providerErrorFrom(err error) *ProviderError {
	var upstream *providerHTTPError
	if errors.As(err, &upstream) && upstream.detail != nil {
		return sanitizeProviderError(upstream.detail.Code)
	}
	return nil
}

func publicVideoTaskID(id string) string {
	return providerTaskID(id)
}

func providerTaskID(id string) string {
	if len(id) == 0 || len(id) > 256 {
		return ""
	}
	for _, ch := range id {
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' {
			continue
		}
		return ""
	}
	return id
}

func providerRetryAfter(raw string, now time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if seconds, err := strconv.ParseUint(raw, 10, 31); err == nil {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if at, err := http.ParseTime(raw); err == nil && at.After(now) {
		return at
	}
	return time.Time{}
}
