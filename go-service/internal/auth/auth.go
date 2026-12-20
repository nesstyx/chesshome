// Package auth — JWT/cookie-аутентификация, совместимая с Node.js.
//
// Токены выпускает только Node (routes/auth.js): HS256, payload
// { userId, username, ph }, срок 7 дней. Go лишь ПРОВЕРЯЕТ те же токены,
// поэтому пользователи, вошедшие через Node, проходят и на Go-сервисе —
// общий HttpOnly cookie ch_token + запасной Bearer-заголовок.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"chesshome-go/internal/platform"
)

// Claims — payload JWT из routes/auth.js.
type Claims struct {
	UserID   string `json:"userId"`
	Username string `json:"username"`
	PH       string `json:"ph"` // sha256(password_hash)[:12] — метка пароля
	jwt.RegisteredClaims
}

// parseCookieHeader — порт parseCookieHeader из http/cookies.js.
func parseCookieHeader(header string) map[string]string {
	out := map[string]string{}
	if header == "" {
		return out
	}
	for _, pair := range strings.Split(header, ";") {
		idx := strings.Index(pair, "=")
		if idx < 0 {
			continue
		}
		k := strings.TrimSpace(pair[:idx])
		v := strings.TrimSpace(pair[idx+1:])
		if k == "" {
			continue
		}
		if dec, err := urlUnescape(v); err == nil {
			out[k] = dec
		} else {
			out[k] = v
		}
	}
	return out
}

// urlUnescape — decodeURIComponent с fallback на исходную строку.
func urlUnescape(s string) (string, error) {
	return urlUnescapeStrict(s)
}

func urlUnescapeStrict(s string) (string, error) {
	// encoding/Unescape отклоняет '+' как плюс — как decodeURIComponent,
	// который '+' НЕ превращает в пробел. Раскодируем %XX вручную.
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) {
			hi, ok1 := hexVal(s[i+1])
			lo, ok2 := hexVal(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(byte(hi<<4 | lo))
				i += 2
				continue
			}
			return "", fmt.Errorf("bad percent escape")
		}
		b.WriteByte(c)
	}
	return b.String(), nil
}

func hexVal(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	}
	return 0, false
}

// GetAuthToken — приоритет HttpOnly cookie ch_token, затем Bearer
// (см. http/cookies.js getAuthToken).
func GetAuthToken(r *http.Request) string {
	cookies := parseCookieHeader(r.Header.Get("Cookie"))
	if t := cookies["ch_token"]; t != "" {
		return t
	}
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// VerifyToken — jwt.verify(auth, JWT_SECRET): только HS256, проверка exp.
func VerifyToken(token, secret string) (*Claims, error) {
	parsed, err := jwt.ParseWithClaims(token, &Claims{}, func(t *jwt.Token) (any, error) {
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		return nil, err
	}
	claims, ok := parsed.Claims.(*Claims)
	if !ok || !parsed.Valid {
		return nil, fmt.Errorf("invalid token")
	}
	return claims, nil
}

// VerifyTokenOptional — для публичных GET: токен может отсутствовать/быть
// битым, это не ошибка.
func VerifyTokenOptional(r *http.Request, secret string) *Claims {
	t := GetAuthToken(r)
	if t == "" {
		return nil
	}
	c, err := VerifyToken(t, secret)
	if err != nil {
		return nil
	}
	return c
}

// pwdTag — crypto.createHash('sha256').update(hash).digest('hex').slice(0,12).
func PwdTag(passwordHash string) string {
	sum := sha256.Sum256([]byte(passwordHash))
	return hex.EncodeToString(sum[:])[:12]
}

// ── device-cookie (HMAC-подпись, как signDeviceId/verifyDeviceDeviceId в core.js)
var deviceIDRe = regexp.MustCompile(`(?i)^dev_[0-9a-f-]{36}$`)

func signDeviceID(id, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(id))
	return id + "." + hex.EncodeToString(mac.Sum(nil))[:24]
}

// VerifyDeviceCookie проверяет подпись ch_device_id (подмена невозможна).
func VerifyDeviceCookie(raw, secret string) string {
	if raw == "" {
		return ""
	}
	dot := strings.LastIndex(raw, ".")
	if dot < 0 {
		return ""
	}
	id, sig := raw[:dot], raw[dot+1:]
	if !deviceIDRe.MatchString(id) || sig == "" {
		return ""
	}
	expected := signDeviceID(id, secret)[len(id)+1:]
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return ""
	}
	return id
}

// EnsureDeviceID возвращает deviceId из cookie; если нет/битый — генерирует
// новый и ставит cookie (как deviceId-мидлварь в core.js: HttpOnly, 5 лет).
func EnsureDeviceID(w http.ResponseWriter, r *http.Request, secret string) string {
	cookies := parseCookieHeader(r.Header.Get("Cookie"))
	if id := VerifyDeviceCookie(cookies["ch_device_id"], secret); id != "" {
		return id
	}
	id := "dev_" + newUUID()
	http.SetCookie(w, &http.Cookie{
		Name:     "ch_device_id",
		Value:    signDeviceID(id, secret),
		Path:     "/",
		MaxAge:   int((5 * 365 * 24 * time.Hour).Seconds()),
		HttpOnly: true,
		Secure:   platform.CurrentConfig != nil && platform.IsProd(),
		SameSite: http.SameSiteLaxMode,
	})
	return id
}

func newUUID() string {
	return uuid.NewString()
}

// GuestViewKey — стабильный ключ гостя БЕЗ cookies (F-101): раньше каждый
// запрос без ch_device_id получал новый dev_<uuid> и накручивал просмотры.
// Ключ = HMAC(secret, IP + UA) — один гость = один просмотр на статью.
func GuestViewKey(r *http.Request, secret string) string {
	ip := r.RemoteAddr
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		// берём первый адрес цепочки (клиентский)
		if i := indexByteStr(fwd, ','); i > 0 {
			fwd = fwd[:i]
		}
		ip = trimSpaceStr(fwd)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ip + "|" + r.UserAgent()))
	return "g:" + hex.EncodeToString(mac.Sum(nil))[:24]
}

func indexByteStr(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func trimSpaceStr(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}
