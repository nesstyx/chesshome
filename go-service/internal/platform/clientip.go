// clientip.go — порт http/client-ip.js + trust proxy из Express.
//
// Приоритеты те же: X-Forwarded-For (если сосед — доверенный прокси),
// затем X-Real-IP (тоже только от доверенного), затем TCP-сосед.
package platform

import (
	"net"
	"net/http"
	"regexp"
	"strings"
)

var privateIPv4 = regexp.MustCompile(`^(10\.|192\.168\.|127\.)`)
var private172 = regexp.MustCompile(`^172\.(\d{1,2})\.`)
var ipv6ULA = regexp.MustCompile(`(?i)^f[cd][0-9a-f]{2}:`)

// isTrustedProxyPeer — private/loopback-сосед считается нашим прокси.
func isTrustedProxyPeer(peer string) bool {
	p := strings.TrimPrefix(peer, "::ffff:")
	if p == "::1" || p == "127.0.0.1" || strings.HasPrefix(p, "127.") {
		return true
	}
	if strings.HasPrefix(p, "10.") || strings.HasPrefix(p, "192.168.") {
		return true
	}
	if m := private172.FindStringSubmatch(p); m != nil {
		// вторая октета 16..31
		n := 0
		for _, ch := range m[1] {
			n = n*10 + int(ch-'0')
		}
		if n >= 16 && n <= 31 {
			return true
		}
	}
	if ipv6ULA.MatchString(p) {
		return true
	}
	return false
}

func cleanIPHeader(v string) string {
	ip := strings.TrimSpace(strings.Split(v, ",")[0])
	if net.ParseIP(ip) != nil {
		return ip
	}
	return ""
}

// getIP — реальный IP клиента с учётом TRUST_PROXY.
// loopback-режим: сосед-прокси считается одним доверенным хопом, берём
// крайний левый (клиентский) адрес из X-Forwarded-For.
// числовой режим N: N крайних правых записей — прокси, клиент — за ними.
func GetIP(r *http.Request) string {
	peer := ""
	if r.RemoteAddr != "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			peer = host
		} else {
			peer = r.RemoteAddr
		}
	}
	trustedPeer := isTrustedProxyPeer(peer)

	xff := r.Header.Get("X-Forwarded-For")
	hops := 0
	// loopback-режим доверяет столько хопов, сколько подряд идущих доверенных
	// адресов с правого края (на практике — nginx на той же машине: 1).
	if trustedPeer {
		hops = 1
	}
	if !trustedPeer {
		hops = 0
	}
	// TRUST_PROXY=N перекрывает loopback-логику (см. config.go).
	cfg := CurrentConfig
	if cfg != nil && !cfg.TrustProxyLoop {
		hops = cfg.TrustProxyHops
	}

	if hops > 0 && xff != "" {
		parts := strings.Split(xff, ",")
		// client, proxy1, proxy2 ... — клиент слева; при N доверенных хопах
		// клиентская запись имеет индекс len-N-1 (если таких записей хватает).
		idx := len(parts) - hops - 1
		if idx >= 0 {
			cand := strings.TrimSpace(parts[idx])
			if net.ParseIP(cand) != nil {
				return cand
			}
		}
		if len(parts) > 0 {
			cand := strings.TrimSpace(parts[0])
			if net.ParseIP(cand) != nil {
				return cand
			}
		}
	}
	if trustedPeer {
		if xr := cleanIPHeader(r.Header.Get("X-Real-IP")); xr != "" {
			return xr
		}
	}
	if peer == "" {
		return "unknown"
	}
	return peer
}

func IsLocalIP(ip string) bool {
	if ip == "" || ip == "unknown" {
		return true
	}
	if ip == "127.0.0.1" || ip == "::1" || ip == "::ffff:127.0.0.1" {
		return true
	}
	if strings.HasPrefix(ip, "::ffff:127.") {
		return true
	}
	return false
}
