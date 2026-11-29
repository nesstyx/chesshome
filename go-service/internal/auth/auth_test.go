// auth_test.go — контракты JWT/cookie с Node (jsonwebtoken HS256).
package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "test_secret_0123456789_abcdefghijklmnop_0123456789"

// nodeStyleToken — выпускает токен с тем же payload-контрактом, что
// jwt.sign({userId, username, ph}, secret, {expiresIn:'7d'}) в Node.
func nodeStyleToken(t *testing.T, userID, username, ph string) string {
	t.Helper()
	claims := Claims{
		UserID:   userID,
		Username: username,
		PH:       ph,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(7 * 24 * time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestVerifyTokenHS256(t *testing.T) {
	tok := nodeStyleToken(t, "u-123", "Fedya", "abcdef123456")
	c, err := VerifyToken(tok, testSecret)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if c.UserID != "u-123" || c.Username != "Fedya" || c.PH != "abcdef123456" {
		t.Fatalf("claims mismatch: %+v", c)
	}
}

func TestVerifyTokenRejectsWrongSecret(t *testing.T) {
	tok := nodeStyleToken(t, "u-1", "a", "")
	if _, err := VerifyToken(tok, "another_secret_0123456789_abcdefghijklmn"); err == nil {
		t.Fatal("expected error for wrong secret")
	}
}

func TestVerifyTokenRejectsOtherAlg(t *testing.T) {
	// none/RS256 и прочие должны быть отвергнуты (WithValidMethods HS256).
	tok, err := jwt.NewWithClaims(jwt.SigningMethodNone, Claims{UserID: "x"}).
		SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil || tok == "" {
		t.Skip("none-signing unavailable")
	}
	if _, err := VerifyToken(tok, testSecret); err == nil {
		t.Fatal("alg=none must be rejected")
	}
}

func TestVerifyTokenExpired(t *testing.T) {
	claims := Claims{UserID: "u", RegisteredClaims: jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
	}}
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testSecret))
	if _, err := VerifyToken(tok, testSecret); err == nil {
		t.Fatal("expired token must be rejected")
	}
}

func TestGetAuthTokenCookiePriority(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("Cookie", "ch_token=cookie-token; other=1")
	r.Header.Set("Authorization", "Bearer header-token")
	if got := GetAuthToken(r); got != "cookie-token" {
		t.Fatalf("cookie must win, got %q", got)
	}
	r2 := httptest.NewRequest(http.MethodGet, "/x", nil)
	r2.Header.Set("Authorization", "Bearer header-token")
	if got := GetAuthToken(r2); got != "header-token" {
		t.Fatalf("bearer fallback, got %q", got)
	}
	if got := GetAuthToken(httptest.NewRequest(http.MethodGet, "/x", nil)); got != "" {
		t.Fatalf("no token expected, got %q", got)
	}
}

func TestPwdTagParity(t *testing.T) {
	// crypto.createHash('sha256').update('x').digest('hex').slice(0,12)
	// sha256('x') = 2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881
	if got := PwdTag("x"); got != "2d711642b726" {
		t.Fatalf("PwdTag parity: %q", got)
	}
}

func TestDeviceCookieRoundtrip(t *testing.T) {
	id := "dev_0f4b0e6a-1111-4c9c-8a35-0d0e2b5a6b7c"
	signed := signDeviceID(id, testSecret)
	if VerifyDeviceCookie(signed, testSecret) != id {
		t.Fatal("valid device cookie must verify")
	}
	// Подмена id внутри подписанного значения → отвергается.
	tampered := strings.Replace(signed, "1111", "2222", 1)
	if VerifyDeviceCookie(tampered, testSecret) != "" {
		t.Fatal("tampered device cookie must fail")
	}
	if VerifyDeviceCookie("garbage", testSecret) != "" {
		t.Fatal("garbage must fail")
	}
}
