// secrets.go — порт security/secrets.js: constant-time сравнение секретов.
// Обе стороны хэшируются SHA-256 (длины выравниваются), затем
// постоянновременное сравнение — тайминг не раскрывает байты секрета.
package platform

import (
	"crypto/hmac"
	"crypto/sha256"
)

func SafeSecretEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return hmac.Equal(ha[:], hb[:])
}
