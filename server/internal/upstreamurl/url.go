// Package upstreamurl 统一控制面与网关的上游 API 地址拼接。
package upstreamurl

import (
	"net/url"
	"regexp"
	"strings"
)

var versionSuffix = regexp.MustCompile(`(?i)/v[0-9]+$`)

const TokonOrigin = "https://tokon.tech"

// IsTokonBase 只接受已知的 Tokon 根和 API 前缀。
func IsTokonBase(baseURL string) bool {
	switch strings.TrimRight(baseURL, "/") {
	case TokonOrigin, TokonOrigin + "/v1", TokonOrigin + "/api/v3":
		return true
	}
	return false
}

// Join 将协议路径拼到供应商的服务根或版本化 API 前缀。
func Join(baseURL, path string) string {
	base := strings.TrimRight(baseURL, "/")
	// Tokon 模型目录与 Ark 视频任务位于不同版本前缀，按同一前缀拼接会让其中一个接口返回 404。
	if IsTokonBase(base) {
		if path == "/v1/models" || path == "/models" {
			return TokonOrigin + "/v1/models"
		}
		if path == "/v1/images/generations" {
			return TokonOrigin + "/v1/images/generations"
		}
		if path == "/contents/generations/tasks" || strings.HasPrefix(path, "/contents/generations/tasks/") {
			return TokonOrigin + "/api/v3" + path
		}
	}
	parsed, err := url.Parse(base)
	// 原先固定追加 /v1，使 Ark 的 /api/v3 变成 /api/v3/v1 并返回 404。
	// 显式版本前缀应保留上游版本；未带版本的旧地址仍追加标准 /v1。
	if err == nil && versionSuffix.MatchString(parsed.Path) && strings.HasPrefix(path, "/v1/") {
		path = strings.TrimPrefix(path, "/v1")
	}
	return base + path
}
