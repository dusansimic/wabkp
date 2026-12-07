package auth

import (
	"net"
	"net/netip"
	"strings"
)

// ClientIP returns the IP of the client of a request.
//
// peer is the address of the TCP peer ("ip:port"). forwarded are the values of
// the X-Forwarded-For header. The header is used only when the peer is in
// trusted (a reverse proxy that you run). Then the result is the rightmost
// address in the header that is not in trusted: the proxies add the address
// they see on the right, so the entries on the left can be faked by a client.
// Without a trusted peer the result is the IP of the peer.
func ClientIP(peer string, forwarded []string, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(peer)
	if err != nil {
		host = peer
	}
	peerIP, err := netip.ParseAddr(host)
	if err != nil || !inPrefixes(peerIP, trusted) {
		return host
	}
	var chain []string
	for _, v := range forwarded {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				chain = append(chain, p)
			}
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		ip, err := netip.ParseAddr(chain[i])
		if err != nil {
			// A broken entry: nothing on its left can be trusted.
			return host
		}
		if !inPrefixes(ip.Unmap(), trusted) {
			return ip.Unmap().String()
		}
	}
	// Every address is a trusted proxy: the client is the leftmost one.
	if len(chain) > 0 {
		if ip, err := netip.ParseAddr(chain[0]); err == nil {
			return ip.Unmap().String()
		}
	}
	return host
}

func inPrefixes(ip netip.Addr, list []netip.Prefix) bool {
	ip = ip.Unmap()
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
