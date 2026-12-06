package netutil

import (
	"net/netip"
	"strings"
)

// NormalizeIPListEntry 校验并归一化名单项：精确 IP 或 CIDR。
// 返回的字符串用于入库与比较；非法输入返回 false。
func NormalizeIPListEntry(value string) (string, bool) {
	entry := strings.TrimSpace(value)
	if entry == "" {
		return "", false
	}
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return "", false
		}
		if prefix.Addr().Is4In6() {
			return "", false
		}
		return prefix.Masked().String(), true
	}
	return NormalizeIP(entry)
}

// IPListContains 判断已归一化的客户端 IP 是否命中名单（精确 IP 或 CIDR）。
// 名单项在入库时已校验；这里遇到无法解析的项按未命中处理。
func IPListContains(entries []string, clientIP string) bool {
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if strings.Contains(entry, "/") {
			if prefix, err := netip.ParsePrefix(entry); err == nil && prefix.Contains(addr) {
				return true
			}
			continue
		}
		if other, err := netip.ParseAddr(entry); err == nil && other == addr {
			return true
		}
	}
	return false
}
