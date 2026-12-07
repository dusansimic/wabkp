package auth

import (
	"net/netip"
	"testing"
)

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	tests := []struct {
		name    string
		peer    string
		xff     []string
		trusted []netip.Prefix
		want    string
	}{
		{"no proxies configured ignores the header", "10.0.0.2:5000", []string{"1.2.3.4"}, nil, "10.0.0.2"},
		{"untrusted peer ignores the header", "8.8.8.8:5000", []string{"1.2.3.4"}, trusted, "8.8.8.8"},
		{"trusted peer without header", "10.0.0.2:5000", nil, trusted, "10.0.0.2"},
		{"one proxy", "10.0.0.2:5000", []string{"1.2.3.4"}, trusted, "1.2.3.4"},
		{"rightmost untrusted, faked entry on the left", "10.0.0.2:5000", []string{"6.6.6.6, 1.2.3.4, 10.0.0.9"}, trusted, "1.2.3.4"},
		{"several header lines", "10.0.0.2:5000", []string{"6.6.6.6", "1.2.3.4"}, trusted, "1.2.3.4"},
		{"all trusted: leftmost", "10.0.0.2:5000", []string{"10.1.1.1, 10.0.0.9"}, trusted, "10.1.1.1"},
		{"broken entry", "10.0.0.2:5000", []string{"1.2.3.4, nonsense"}, trusted, "10.0.0.2"},
		{"ipv6 client", "[fd00::2]:5000", []string{"2001:db8::1"}, trusted, "2001:db8::1"},
		{"mapped ipv4 peer", "[::ffff:10.0.0.2]:5000", []string{"1.2.3.4"}, trusted, "1.2.3.4"},
		{"peer without port", "10.0.0.2", []string{"1.2.3.4"}, trusted, "1.2.3.4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClientIP(tc.peer, tc.xff, tc.trusted); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
