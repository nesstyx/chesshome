// platform_test.go — RateLimiter, GetIP, safeSecretEqual.
package platform

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterWindow(t *testing.T) {
	l := NewRateLimiter(60000, 3)
	for i := 0; i < 3; i++ {
		if !l.Check("ip1").Allowed {
			t.Fatalf("request %d must pass", i+1)
		}
	}
	if l.Check("ip1").Allowed {
		t.Fatal("4th request must be blocked")
	}
	// Другой ключ не затронут
	if !l.Check("ip2").Allowed {
		t.Fatal("ip2 must be independent")
	}
	// После окна счётчик сбрасывается
	l.mu.Lock()
	for k, e := range l.store {
		e.resetAt = time.Now().UnixMilli() - 1
		_ = k
	}
	l.mu.Unlock()
	if !l.Check("ip1").Allowed {
		t.Fatal("after window must pass")
	}
}

func TestRateLimiterHeadersShape(t *testing.T) {
	l := NewRateLimiter(60000, 2)
	h := RateLimit(l, "перебор")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/x", nil)
	req.RemoteAddr = "10.0.0.9:5555"
	h.ServeHTTP(rec, req)
	if rec.Header().Get("X-RateLimit-Limit") != "2" {
		t.Fatalf("limit header: %q", rec.Header().Get("X-RateLimit-Limit"))
	}
	if rec.Header().Get("X-RateLimit-Remaining") != "1" {
		t.Fatalf("remaining header: %q", rec.Header().Get("X-RateLimit-Remaining"))
	}
	// Третий и четвёртый запросы — 429 с тем же сообщением, что в Node.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req)
	if rec3.Code != 429 {
		t.Fatalf("want 429, got %d", rec3.Code)
	}
	if body := rec3.Body.String(); body == "" || rec3.Header().Get("Content-Type") == "" {
		t.Fatal("429 must be JSON")
	}
}

func TestSafeSecretEqual(t *testing.T) {
	if !SafeSecretEqual("secret-value", "secret-value") {
		t.Fatal("equal secrets must match")
	}
	if SafeSecretEqual("secret-value", "secret-valu") {
		t.Fatal("different secrets must not match")
	}
	if SafeSecretEqual("", "x") {
		t.Fatal("empty must not match")
	}
}

func TestGetIPTrustProxyLoopback(t *testing.T) {
	CurrentConfig = &Config{TrustProxyLoop: true}
	// nginx на loopback + $proxy_add_x_forwarded_for: реальный IP клиента —
	// ПОСЛЕДНЯЯ запись XFF (её дописал доверенный nginx); записи левее мог
	// прислать сам клиент — им доверять нельзя.
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:44444"
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 198.51.100.2")
	if got := GetIP(req); got != "198.51.100.2" {
		t.Fatalf("loopback proxy: %q", got)
	}
	// Спуфинг одной записью слева больше не работает.
	reqSpoof := httptest.NewRequest("GET", "/", nil)
	reqSpoof.RemoteAddr = "127.0.0.1:44444"
	reqSpoof.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.2")
	if got := GetIP(reqSpoof); got != "198.51.100.2" {
		t.Fatalf("loopback spoof: %q", got)
	}
	// x-real-ip fallback
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.RemoteAddr = "127.0.0.1:44444"
	req2.Header.Set("X-Real-IP", "203.0.113.9")
	if got := GetIP(req2); got != "203.0.113.9" {
		t.Fatalf("real-ip fallback: %q", got)
	}
	// Прямой недоверенный клиент: заголовки игнорируются (IP-спуфинг).
	req3 := httptest.NewRequest("GET", "/", nil)
	req3.RemoteAddr = "88.12.33.44:1000"
	req3.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := GetIP(req3); got != "88.12.33.44" {
		t.Fatalf("untrusted spoof: %q", got)
	}
}

func TestGetIPNumericTrustProxy(t *testing.T) {
	CurrentConfig = &Config{TrustProxyHops: 2, TrustProxyLoop: false}
	// CF -> nginx -> Go: XFF = "client, CF"; 2 доверенных хопа → клиент слева.
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:44444"
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 198.51.100.2")
	if got := GetIP(req); got != "203.0.113.7" {
		t.Fatalf("numeric hops: %q", got)
	}
}

func TestIsLocalIP(t *testing.T) {
	if !IsLocalIP("127.0.0.1") || !IsLocalIP("::1") || !IsLocalIP("") {
		t.Fatal("loopback must be local")
	}
	if IsLocalIP("203.0.113.7") {
		t.Fatal("public must not be local")
	}
}
