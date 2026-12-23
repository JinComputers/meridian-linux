package core

import (
	"net/netip"
	"strings"
	"testing"
)

func TestDefaultBlackRoutesParseAndCIDRs(t *testing.T) {
	lines := 0
	for _, l := range strings.Split(strings.TrimSpace(DefaultBlackRoutes), "\n") {
		if strings.TrimSpace(l) != "" {
			lines++
		}
	}
	entries := DefaultTunnelDomains()
	const wantDomains = 70
	const wantCIDRs = 9
	const wantTotal = wantDomains + wantCIDRs

	if lines != wantTotal {
		t.Fatalf("DefaultBlackRoutes has %d non-empty lines, want %d", lines, wantTotal)
	}
	if len(entries) != wantTotal {
		t.Fatalf("DefaultTunnelDomains returned %d entries, want %d (dropped or duplicated entry)", len(entries), wantTotal)
	}

	have := make(map[string]bool, len(entries))
	cidrCount := 0
	for _, e := range entries {
		have[e] = true
		if strings.Contains(e, "/") {
			p, err := netip.ParsePrefix(e)
			if err != nil || !p.Addr().Is4() {
				t.Fatalf("invalid IPv4 CIDR in DefaultTunnelDomains: %q (%v)", e, err)
			}
			cidrCount++
		}
	}
	if cidrCount != wantCIDRs {
		t.Fatalf("CIDR count = %d, want %d", cidrCount, wantCIDRs)
	}

	// Проверяем ключевые записи из split-defaults-v1.txt ([domains] + [cidr]).
	required := []string{
		"telegram.org",
		"t.me",
		"whatsapp.com",
		"whatsapp.net",
		"youtube.com",
		"googlevideo.com",
		"instagram.com",
		"facebook.com",
		"openai.com",
		"claude.ai",
		"gemini.google.com",
		"meridianvpn.org",
		"91.108.4.0/22",
		"91.108.8.0/22",
		"91.108.12.0/22",
		"91.108.16.0/22",
		"91.108.20.0/22",
		"91.108.56.0/22",
		"95.161.64.0/20",
		"149.154.160.0/20",
		"185.76.151.0/24",
	}
	for _, req := range required {
		if !have[req] {
			t.Errorf("missing required default entry %q", req)
		}
	}

	// DomainMatcher должен ловить домены и поддомены и игнорировать CIDR.
	m := NewDomainMatcher(entries)
	for _, host := range []string{"www.youtube.com", "web.telegram.org", "cdn.whatsapp.net", "api.openai.com"} {
		if !m.Match(host) {
			t.Errorf("DomainMatcher.Match(%q) = false, want true", host)
		}
	}
	if m.Match("91.108.4.0/22") {
		t.Errorf("DomainMatcher.Match(CIDR) = true, want false")
	}
	if m.Match("example.com") {
		t.Errorf("DomainMatcher.Match(example.com) = true, want false")
	}
}
