package core

import (
	"strings"
)

// mrsProviderName derives the provider identifier mihomo uses for one remote
// .mrs document. The URL's last path segment (without extension) is normalized
// to lowercase letters, digits and dashes.
func mrsProviderName(rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if index := strings.LastIndexAny(trimmed, "/"); index >= 0 {
		trimmed = trimmed[index+1:]
	}
	trimmed = strings.TrimSuffix(strings.ToLower(trimmed), ".mrs")
	var builder strings.Builder
	lastDash := false
	for _, r := range trimmed {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			builder.WriteRune(r)
			lastDash = false
		case !lastDash:
			builder.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(builder.String(), "-")
}

// mrsProviderBehavior maps a provider name to the mihomo behavior type.
func mrsProviderBehavior(name string) string {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "ip-") || strings.HasPrefix(lower, "ipcidr-") || strings.HasPrefix(lower, "geoip-") ||
		strings.Contains(lower, "-geoip-") || strings.HasSuffix(lower, "-geoip") ||
		strings.HasSuffix(lower, "-ip") {
		return "ipcidr"
	}
	for _, part := range strings.FieldsFunc(lower, func(r rune) bool { return r == '-' || r == '_' }) {
		if part == "ip" || part == "ipcidr" || part == "cidr" {
			return "ipcidr"
		}
	}
	return "domain"
}
