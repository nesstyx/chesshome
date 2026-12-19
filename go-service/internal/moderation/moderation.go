// Package moderation — порт кэша «кого прятать» из server/moderation.js.
//
// getModSets раз в 15 секунд читает из БД:
//
//	banned — username_low забаненных;
//	shadow — username_low тенево-забаненных;
//	diary  — username_low с баном комментариев дневника.
//
// commentExclusions/filterVisible/isAuthorVisible работают так же, как в Node:
// сам автор видит своё, админ видит всё.
package moderation

import (
	"context"
	"log"
	"sync"
	"time"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

type modSets struct {
	at     time.Time
	banned map[string]bool
	shadow map[string]bool
	diary  map[string]bool
}

var (
	setsMu    sync.Mutex
	setsCache = modSets{at: time.Unix(0, 0),
		banned: map[string]bool{}, shadow: map[string]bool{}, diary: map[string]bool{}}
	setsTTL = 15 * time.Second
)

// GetModSets — кэш с TTL 15с; при ошибке БД повтор через 3с (как в Node).
// Сбой загрузки НЕ подменяет кэш пустыми наборами: пустые множества
// fail-open'ом раскрывали скрытый контент забаненных на время до ретрая.
func GetModSets(ctx context.Context) modSets {
	setsMu.Lock()
	if time.Since(setsCache.at) < setsTTL {
		cache := setsCache
		setsMu.Unlock()
		return cache
	}
	setsMu.Unlock()

	// SQL выполняется БЕЗ mutex: раньше все запросы модерации
	// сериализовались на время работы PostgreSQL.
	next := modSets{at: time.Now(), banned: map[string]bool{}, shadow: map[string]bool{}, diary: map[string]bool{}}
	loadFailed := false
	rows, err := platform.Query(ctx,
		`SELECT username_low, banned, shadow_banned FROM users WHERE banned = TRUE OR shadow_banned = TRUE`)
	if err == nil {
		for rows.Next() {
			var low string
			var banned, shadow bool
			if rows.Scan(&low, &banned, &shadow) == nil {
				if banned {
					next.banned[low] = true
				}
				if shadow {
					next.shadow[low] = true
				}
			}
		}
		rows.Close()
	} else {
		log.Printf("[Moderation] mod sets: %v", err)
		loadFailed = true
	}
	if drows, derr := platform.Query(ctx, `SELECT username_low FROM dev_diary_comment_bans`); derr == nil {
		for drows.Next() {
			var low string
			if drows.Scan(&low) == nil {
				next.diary[low] = true
			}
		}
		drows.Close()
	}

	setsMu.Lock()
	defer setsMu.Unlock()
	if loadFailed {
		// Последний успешный снимок остаётся активным ещё 3 секунды —
		// пустые множества не подменяют кэш (fail-open).
		if !setsCacheIsEmpty(setsCache) || time.Since(setsCache.at) >= time.Hour {
			stale := cloneModSets(setsCache)
			stale.at = time.Now().Add(-setsTTL + 3*time.Second)
			setsCache = stale
			return stale
		}
	}
	setsCache = next
	return next
}

func setsCacheIsEmpty(s modSets) bool {
	return len(s.banned) == 0 && len(s.shadow) == 0 && len(s.diary) == 0
}

func cloneModSets(s modSets) modSets {
	c := modSets{at: s.at, banned: map[string]bool{}, shadow: map[string]bool{}, diary: map[string]bool{}}
	for k := range s.banned {
		c.banned[k] = true
	}
	for k := range s.shadow {
		c.shadow[k] = true
	}
	for k := range s.diary {
		c.diary[k] = true
	}
	return c
}

// Invalidate — аналог invalidateModSets: сброс после бана.
func Invalidate() {
	setsMu.Lock()
	setsCache.at = time.Unix(0, 0)
	setsMu.Unlock()
}

// commentExclusions — список ников (lowercase), чьи комментарии/посты этот
// зритель НЕ должен видеть. scope='diary' добавляет бан комментариев дневника.
func CommentExclusions(ctx context.Context, viewer *auth.Claims, scope string) []string {
	s := GetModSets(ctx)
	hidden := map[string]bool{}
	for k := range s.banned {
		hidden[k] = true
	}
	for k := range s.shadow {
		hidden[k] = true
	}
	if scope == "diary" {
		for k := range s.diary {
			hidden[k] = true
		}
	}
	if len(hidden) == 0 {
		return []string{}
	}
	if viewer != nil && viewer.Username != "" {
		viewerLow := auth.Lower(viewer.Username)
		if auth.IsSiteAdminName(ctx, viewerLow) {
			return []string{}
		}
		delete(hidden, viewerLow)
	}
	out := make([]string, 0, len(hidden))
	for k := range hidden {
		out = append(out, k)
	}
	return out
}

// FilterAuthors — для списка объектов возвращает только видимые.
// getAuthor возвращает автора элемента (как getAuthor в filterVisible).
func FilterAuthors[T any](ctx context.Context, viewer *auth.Claims, items []T, getAuthor func(T) string, scope string) []T {
	ex := CommentExclusions(ctx, viewer, scope)
	if len(ex) == 0 {
		return items
	}
	set := map[string]bool{}
	for _, e := range ex {
		set[e] = true
	}
	out := make([]T, 0, len(items))
	for _, it := range items {
		if !set[auth.Lower(getAuthor(it))] {
			out = append(out, it)
		}
	}
	return out
}

// IsAuthorVisible — виден ли автор данному зрителю.
func IsAuthorVisible(ctx context.Context, viewer *auth.Claims, author, scope string) bool {
	ex := CommentExclusions(ctx, viewer, scope)
	if len(ex) == 0 {
		return true
	}
	low := auth.Lower(author)
	for _, e := range ex {
		if e == low {
			return false
		}
	}
	return true
}
