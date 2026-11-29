// middleware.go — порты authMiddleware / blogAuthMiddleware из Node.
//
// authMiddleware (core.js):
//  1. токен обязателен (cookie ch_token или Bearer) — иначе 401 «Не авторизован»;
//  2. jwt.verify (HS256) — иначе 401 «Неверный токен»;
//  3. пользователь по username_low должен существовать — 401 «Аккаунт не найден»;
//  4. метка пароля ph: не совпала — 401 «Сессия устарела, войдите заново»;
//  5. banned: разрешены только пути BANNED_ALLOWED_PATHS — 403 «Аккаунт заблокирован…»;
//  6. БД недоступна: GET/HEAD/OPTIONS проходят, изменяющие — 503.
package auth

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"chesshome-go/internal/platform"
)

type ctxKey int

const userKey ctxKey = 1

func contextWithUser(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, userKey, c)
}

var bannedAllowedPaths = []*regexp.Regexp{
	regexp.MustCompile(`^/api/me$`),
	regexp.MustCompile(`^/api/appeals(/|$)`),
	regexp.MustCompile(`^/api/dev-diary/[^/]+/comments$`),
}

// UserFromCtx достаёт claims из запроса, обработанного AuthMiddleware.
func UserFromCtx(r *http.Request) *Claims {
	if v, ok := r.Context().Value(userKey).(*Claims); ok {
		return v
	}
	return nil
}

// authPath — путь без query (аналог req.originalUrl.split('?')[0]).
func authPath(r *http.Request) string {
	p := r.URL.EscapedPath()
	if p == "" {
		p = r.URL.Path
	}
	return p
}

func AuthMiddleware(secret string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := GetAuthToken(r)
			if token == "" {
				platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Не авторизован"})
				return
			}
			claims, err := VerifyToken(token, secret)
			if err != nil {
				platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Неверный токен"})
				return
			}

			u, dbErr := GetUserFresh(r.Context(), lower(claims.Username))
			if dbErr == nil && u != nil {
				// Метка пароля: токен выпущен до последней смены пароля — отозван.
				if claims.PH != "" && claims.PH != PwdTag(u.PasswordHash) {
					platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Сессия устарела, войдите заново"})
					return
				}
				if u.Banned {
					p := authPath(r)
					allowed := false
					for _, rx := range bannedAllowedPaths {
						if rx.MatchString(p) {
							allowed = true
							break
						}
					}
					if !allowed {
						msg := "Аккаунт заблокирован"
						if u.BanReason != nil && *u.BanReason != "" {
							msg += ": " + *u.BanReason
						}
						platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": msg})
						return
					}
				}
				next.ServeHTTP(w, r.WithContext(contextWithUser(r.Context(), claims)))
				return
			}
			if dbErr != nil {
				// БД недоступна: чтение пропускаем, изменения закрываем (см. core.js).
				switch r.Method {
				case http.MethodGet, http.MethodHead, http.MethodOptions:
					next.ServeHTTP(w, r.WithContext(contextWithUser(r.Context(), claims)))
				default:
					platform.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "Сервис временно недоступен, попробуйте через минуту"})
				}
				return
			}
			// Пользователь не найден (БД ответила, строки нет).
			platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Аккаунт не найден"})
		})
	}
}

// TokenOnlyMiddleware — порт blogAuthMiddleware/newsAuthMiddleware:
// токен обязателен и валиден, БД не проверяется.
func TokenOnlyMiddleware(secret string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := GetAuthToken(r)
			if token == "" {
				platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Войдите, чтобы выполнить это действие"})
				return
			}
			claims, err := VerifyToken(token, secret)
			if err != nil {
				platform.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Неверный токен"})
				return
			}
			next.ServeHTTP(w, r.WithContext(contextWithUser(r.Context(), claims)))
		})
	}
}

// RequireAdmin — порт requireAdmin из core.js (роль admin в БД).
func RequireAdmin(w http.ResponseWriter, r *http.Request) (*User, bool) {
	claims := UserFromCtx(r)
	if claims == nil {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	u, err := GetUser(ctx, lower(claims.Username))
	if err != nil || u == nil || u.Role != "admin" {
		platform.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "Нет прав"})
		return nil, false
	}
	return u, true
}
