// Package shared — общие хелперы доменных хендлеров, порты _shared.js и
// локальных функций роутов (cleanBio, makeSlug, pgnMeta, sniffImageMime…).
package shared

import (
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ParsePagination — порт parsePagination из routes/_shared.js.
type Pagination struct {
	Limit  int
	Offset int
	Page   int
}

func ParsePagination(query map[string]string, defaultLimit, maxLimit int) Pagination {
	limit := parseIntOr(query["limit"], 0)
	if limit < 1 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	offset := parseIntOr(query["offset"], 0)
	if offset < 0 {
		offset = 0
	}
	page := parseIntOr(query["page"], 0)
	if page < 1 {
		page = 1
	}
	return Pagination{Limit: limit, Offset: offset, Page: page}
}

func parseIntOr(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

// DecodeBlogField — base64-обход WAF для длинных markdown-полей
// (routes/_shared.js decodeBlogField).
func DecodeBlogField(value, encoding string) string {
	if encoding != "b64" {
		return value
	}
	if dec, err := base64.StdEncoding.DecodeString(value); err == nil {
		return string(dec)
	}
	return value
}

// CleanBio — чистка описания профиля (routes/users.js): CRLF→LF, вырезание
// невидимых символов, trim; «только пробелы» → пусто.
var invisibleRe = regexp.MustCompile(`[\x{00AD}\x{034F}\x{115F}\x{1160}\x{180E}\x{200B}\x{2060}\x{2800}\x{3164}\x{FEFF}\x{FFA0}\x{202A}-\x{202E}\x{2066}-\x{2069}\x{0000}-\x{0009}\x{000B}-\x{001F}\x{007F}-\x{009F}]`)

func CleanBio(raw string) string {
	cleaned := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	cleaned = strings.TrimSpace(invisibleRe.ReplaceAllString(cleaned, ""))
	// Если кроме пробелов и нулевой ширины символов ничего нет — пусто
	// (JS: cleaned.replace(/[\s\u200C\u200D\u200E\u200F\uFE0F]/gu, '') === '').
	rest := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		switch r {
		case 0x200C, 0x200D, 0x200E, 0x200F, 0xFE0F:
			return -1
		}
		return r
	}, cleaned)
	if rest == "" {
		return ""
	}
	return cleaned
}

// MakeSlug — порт makeSlug из routes/forum.js (транслит, нормализация,
// лимит 40 символов + первые 6 символов uuid).
var cyrMap = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "yo",
	'ж': "zh", 'з': "z", 'и': "i", 'й': "j", 'к': "k", 'л': "l", 'м': "m",
	'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t", 'у': "u",
	'ф': "f", 'х': "kh", 'ц': "ts", 'ч': "ch", 'ш': "sh", 'щ': "shch",
	'ъ': "", 'ы': "y", 'ь': "", 'э': "e", 'ю': "yu", 'я': "ya",
}

func MakeSlug(title, id string) string {
	lower := strings.ToLower(title)
	var b strings.Builder
	for _, r := range lower {
		if rep, ok := cyrMap[r]; ok {
			b.WriteString(rep)
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			continue
		}
		b.WriteRune('-')
	}
	s := b.String()
	// сворачиваем повторные '-' и режем края — как [^a-z0-9]+ → '-' + trim
	s = strings.Trim(reduceDashes(s), "-")
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		s = "topic"
	}
	suffix := id
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	return s + "-" + suffix
}

var dashRun = regexp.MustCompile(`-+`)

func reduceDashes(s string) string { return dashRun.ReplaceAllString(s, "-") }

// LocalMidnight — new Date().setHours(0,0,0,0): полночь в таймзоне сервера.
func LocalMidnight(now time.Time) int64 {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).UnixMilli()
}

// SeasonDay — getCurrentSeasonDay из routes/quests.js.
func SeasonDay(now, seasonStart time.Time) int64 {
	day := int64(now.Sub(seasonStart).Hours()/24) + 1
	if day < 1 {
		day = 1
	}
	return day
}

// UUIDRe — регэксп UUID из changelog.js.
var UUIDRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// IsUUID — проверка по UUIDRe.
func IsUUID(s string) bool { return UUIDRe.MatchString(s) }
