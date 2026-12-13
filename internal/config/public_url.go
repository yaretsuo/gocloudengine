package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// PublicURL is a base for browser links, not an arbitrary URI. Keep optional
// deployment path prefixes; query, fragment and userinfo cannot form a base.
func validatePublicURL(value string, production bool) error {
	bad := fmt.Errorf("PUBLIC_BASE_URL must be an absolute HTTP(S) URL with a valid host/port, no credentials, query or fragment (HTTPS in production)")
	if strings.ContainsAny(value, "\\#") || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return bad
	}
	u, err := url.Parse(value)
	if err != nil || !u.IsAbs() || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return bad
	}
	if production && u.Scheme != "https" {
		return bad
	}
	host := u.Hostname()
	if ip, e := netip.ParseAddr(host); e == nil {
		if ip.Is6() && !strings.HasPrefix(u.Host, "[") {
			return bad
		}
	} else {
		// ASCII DNS names (punycode for IDN), including local service names.
		if strings.HasPrefix(u.Host, "[") || len(host) > 253 {
			return bad
		}
		for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
			if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				return bad
			}
			for _, ch := range label {
				if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
					return bad
				}
			}
		}
	}
	if strings.HasSuffix(u.Host, ":") {
		return bad
	}
	if port := u.Port(); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return bad
		}
	}
	return nil
}

// After public URL validation, use the same normalized scheme to select the
// OCI ingress policy. The router still verifies the proxy on each request.
func ociRequiresTLS(value string, trustProxy bool) (bool, error) {
	u, err := url.Parse(value)
	if err != nil || u.Path != "" || u.RawPath != "" {
		return false, fmt.Errorf("OCI PUBLIC_BASE_URL must be an origin with no path")
	}
	if u.Scheme == "https" {
		return true, nil
	}
	if u.Scheme != "http" || u.Hostname() != "127.0.0.1" || trustProxy {
		return false, fmt.Errorf("OCI HTTP requires a 127.0.0.1 origin without a trusted proxy")
	}
	return false, nil
}
