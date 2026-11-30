package analytics

import (
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"
)

// VisitorIP is shared by browser collection and signed event forwarding. The collector may
// receive an IPv4 address written as an IPv6-mapped address from a trusted proxy.
func VisitorIP(value string) string {
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Zone() != "" {
		return ""
	}
	return ip.Unmap().String()
}

func ValidForwardedUserAgent(value string) bool {
	return len(value) <= 1024 && strings.TrimSpace(value) != "" && utf8.ValidString(value) &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}
