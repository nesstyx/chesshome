// clientip.go — порт http/client-ip.js + trust proxy из Express.
//
// Приоритеты те же: X-Forwarded-For (если сосед — доверенный прокси),
// затем X-Real-IP (тоже только от доверенного), затем TCP-сосед.
package platform

import (
	"log"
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
// loopback-режим: сосед-прокси считается одним доверенным хопом.
// числовой режим N: N доверенных хопов (TCP-сосед + записи XFF справа).
// Семантика как у Express (trust proxy = N): клиентская запись XFF находится
// ровно ЗА N доверенными записями с ПРАВОГО края (nginx с
// $proxy_add_x_forwarded_for дописывает реальный IP клиента в конец, поэтому
// при одном nginx клиент — последняя запись). Раньше индекс считался на
// единицу левее (len-N-1), т.е. сервис доверял на один хоп больше nginx —
// и атакующий подменял IP одной записью X-Forwarded-For, обходя все лимитеры.
var warnedTrustProxy bool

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
		// TRUST_PROXY=0 за nginx означает, что все клиенты для лимитёра —
		// 127.0.0.1 в одном бакете. Предупреждаем один раз на процесс.
		if hops == 0 && xff != "" && !warnedTrustProxy {
			warnedTrustProxy = true
			log.Println("[clientip] WARNING: запрос пришёл с X-Forwarded-For, но TRUST_PROXY=0 — все клиенты считаются одним IP (общий rate-bucket)")
		}
	}

	if hops > 0 && xff != "" {
		parts := strings.Split(xff, ",")
		// client, proxy1, proxy2 ... — при N доверенных хопах клиентская запись
		// имеет индекс len-N (если таких записей хватает; TCP-сосед — первый из N).
		idx := len(parts) - hops
		if idx < 0 {
			// XFF короче, чем доверенных хопов: отдаём ближайшую к клиенту запись,
			// которую мог добавить прокси (записей атакующего слева быть не могло).
			idx = 0
		}
		cand := strings.TrimSpace(parts[idx])
		if net.ParseIP(cand) != nil {
			return cand
		}
		// Клиентская позиция занята мусором (некорректный TRUST_PROXY) — не
		// возвращаем никогда запись левее: спуфинг исключён. Валидируем справа
		// налево записи, добавленные доверенными прокси.
		for i := len(parts) - 1; i > idx; i-- {
			cand := strings.TrimSpace(parts[i])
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
