// Service — держит секрет для JWT-проверок (тонкая обёртка для api-пакета).
package auth

import "net/http"

type Service struct {
	Secret string
}

// Verify — опциональная проверка токена для публичных GET.
func (s *Service) Verify(r *http.Request) *Claims { return VerifyTokenOptional(r, s.Secret) }
