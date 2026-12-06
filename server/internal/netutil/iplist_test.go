package netutil

import "testing"

func TestIPListEntryAndMatch(t *testing.T) {
	for _, bad := range []string{"", " ", "abc", "1.2.3.4/33", "::ffff:1.2.3.4/120", "1.2.3"} {
		if _, ok := NormalizeIPListEntry(bad); ok {
			t.Errorf("%q 不应被接受", bad)
		}
	}
	if got, ok := NormalizeIPListEntry("203.0.113.9/24"); !ok || got != "203.0.113.0/24" {
		t.Errorf("CIDR 应归一为网络地址: %q %v", got, ok)
	}
	if got, ok := NormalizeIPListEntry("::ffff:1.2.3.4"); !ok || got != "1.2.3.4" {
		t.Errorf("IPv4 映射地址应归一: %q %v", got, ok)
	}
	list := []string{"203.0.113.0/24", "198.51.100.7", "2001:db8::/32"}
	for ip, want := range map[string]bool{
		"203.0.113.200": true, "203.0.114.1": false, "198.51.100.7": true, "198.51.100.8": false,
		"2001:db8::1": true, "2001:db9::1": false, "not-an-ip": false,
	} {
		if got := IPListContains(list, ip); got != want {
			t.Errorf("IPListContains(%q) = %v, want %v", ip, got, want)
		}
	}
}
