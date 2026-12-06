package middleware

import (
	"net"
	"net/http"
	"net/netip"
)

// NewTrustedSubnetMiddleware checks X-Real-IP only for direct peers in the proxy CIDR.
// Both CIDRs and a single valid X-Real-IP header are required.
func NewTrustedSubnetMiddleware(clientCIDR, proxyCIDR string) func(http.Handler) http.Handler {
	_, clients, _ := net.ParseCIDR(clientCIDR)
	_, proxies, _ := net.ParseCIDR(proxyCIDR)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer, err := netip.ParseAddrPort(r.RemoteAddr)
			if clients == nil || proxies == nil || err != nil || !proxies.Contains(peer.Addr().AsSlice()) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			values := r.Header.Values("X-Real-IP")
			if len(values) != 1 || !clients.Contains(net.ParseIP(values[0])) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
