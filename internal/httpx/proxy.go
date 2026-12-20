package httpx

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type verifiedProxyKey struct{}
type unixPeerKey struct{}
type unixPeer uint8

const (
	tcpPeer unixPeer = iota
	unixOther
	unixLocal
	unixProxy
)

// WithUnixPeer records the local or TLS proxy identity checked by ConnContext.
func WithUnixPeer(ctx context.Context, local, proxy bool) context.Context {
	peer := unixOther
	switch {
	case local:
		peer = unixLocal
	case proxy:
		peer = unixProxy
	}
	return context.WithValue(ctx, unixPeerKey{}, peer)
}

func unixPeerFrom(ctx context.Context) unixPeer {
	peer, _ := ctx.Value(unixPeerKey{}).(unixPeer)
	return peer
}

// IsLocalUnixPeer checks the socket identity supplied by a trusted ConnContext.
func IsLocalUnixPeer(ctx context.Context) bool { return unixPeerFrom(ctx) == unixLocal }

// ParseTrustedProxies accepts exact IPs and CIDRs, never hostnames. Trusting
// every address would make a direct caller a proxy and is rejected.
func ParseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var result []netip.Prefix
	for _, text := range strings.Split(raw, ",") {
		text = strings.TrimSpace(text)
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			addr, e := netip.ParseAddr(text)
			if e != nil || addr.Zone() != "" {
				return nil, fmt.Errorf("invalid TRUSTED_PROXY_CIDRS entry %q", text)
			}
			addr = addr.Unmap()
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		if prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, fmt.Errorf("TRUSTED_PROXY_CIDRS must contain specific IPv4/IPv6 networks")
		}
		result = append(result, prefix.Masked())
	}
	return result, nil
}

// RealIP retains the old switch for source compatibility, but a switch alone
// never grants trust. The socket peer must match the explicit allowlist.
func RealIP(enabled bool, proxies ...netip.Prefix) func(http.Handler) http.Handler {
	trusted := func(addr netip.Addr) bool {
		for _, prefix := range proxies {
			if prefix.Contains(addr.Unmap()) {
				return true
			}
		}
		return false
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			peer, err := netip.ParseAddr(host)
			proxyPeer := enabled && (unixPeerFrom(r.Context()) == unixProxy || (err == nil && trusted(peer)))
			if proxyPeer {
				// Walk toward the client from the socket peer; the first
				// untrusted hop is the identity. Never skip malformed hops or
				// fall back to the independently spoofable X-Real-IP.
				xff := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
				if len(xff) > 0 && len(xff) <= 4096 {
					parts := strings.Split(xff, ",")
					valid := len(parts) <= 32
					chain := make([]netip.Addr, 0, len(parts))
					for _, part := range parts {
						ip, e := netip.ParseAddr(strings.TrimSpace(part))
						if e != nil || ip.Zone() != "" {
							valid = false
							break
						}
						chain = append(chain, ip.Unmap())
					}
					if valid {
						for i := len(chain) - 1; i >= 0; i-- {
							peer = chain[i]
							if !trusted(peer) {
								break
							}
						}
						r.RemoteAddr = peer.String()
						r = r.WithContext(context.WithValue(r.Context(), verifiedProxyKey{}, true))
					}
				}
			}
			// Downstream code only consumes the normalized RemoteAddr.
			r.Header.Del("X-Forwarded-For")
			r.Header.Del("X-Real-IP")
			r.Header.Del("Forwarded")
			if !proxyPeer {
				r.Header.Del("X-Forwarded-Proto")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireTLSIngress prevents direct production API/UI access even by a caller
// that can reach the private app network. Local operational probes remain usable.
func RequireTLSIngress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer := unixPeerFrom(r.Context())
		if peer == unixOther {
			http.Error(w, "TLS ingress required", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/metrics":
			if peer == unixProxy {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
			return
		case "/healthz", "/readyz":
			next.ServeHTTP(w, r)
			return
		}
		verified, _ := r.Context().Value(verifiedProxyKey{}).(bool)
		proto := r.Header.Values("X-Forwarded-Proto")
		if !verified || len(proto) != 1 || proto[0] != "https" {
			http.Error(w, "TLS ingress required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
