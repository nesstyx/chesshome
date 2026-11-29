// shared_test.go — паритет с routes/_shared.js и локальными функциями Node.
package shared

import (
	"testing"
	"time"
)

func TestDecodeBlogField(t *testing.T) {
	// base64('Привет') = 0J/RgNC40LLQtdGC
	if got := DecodeBlogField("0J/RgNC40LLQtdGC", "b64"); got != "Привет" {
		t.Fatalf("b64 decode: %q", got)
	}
	// без encoding — значение не трогаем
	if got := DecodeBlogField("0J/RgNC40LLQtdGC", ""); got != "0J/RgNC40LLQtdGC" {
		t.Fatalf("no-encoding passthrough: %q", got)
	}
	// битый base64 — passthrough (как в Node: catch → return value)
	if got := DecodeBlogField("!!!not-base64!!!", "b64"); got != "!!!not-base64!!!" {
		t.Fatalf("broken b64 passthrough: %q", got)
	}
}

func TestCleanBio(t *testing.T) {
	if got := CleanBio("  Привет\r\nмир  "); got != "Привет\nмир" {
		t.Fatalf("CRLF→LF+trim: %q", got)
	}
	// нулевая ширина/невидимые вырезаются
	if got := CleanBio("a\u200Bb\uFEFF"); got != "ab" {
		t.Fatalf("invisible stripped: %q", got)
	}
	// только пробелы и невидимые → пусто
	if got := CleanBio(" \u200C \u200D \t "); got != "" {
		t.Fatalf("spaces-only → empty: %q", got)
	}
	// управляющие символы (кроме LF) вырезаются
	if got := CleanBio("ok\x01\x02now"); got != "oknow" {
		t.Fatalf("control chars: %q", got)
	}
	// LF сохраняется (в классе INVISIBLE_RE нет \u000A)
	if got := CleanBio("l1\nl2"); got != "l1\nl2" {
		t.Fatalf("LF preserved: %q", got)
	}
}

func TestMakeSlugParity(t *testing.T) {
	// Транслит + нормализация: те же правила, что в makeSlug.
	got := MakeSlug("Привет, Мир! Это тест", "e05664af-8bf9-4e2c-b6b0-5af16c0f04a2")
	if got != "privet-mir-eto-test-e05664" {
		t.Fatalf("slug parity: %q", got)
	}
	// Только запрещённые символы → 'topic'
	if got := MakeSlug("!!!", "abcdef-1234"); got != "topic-abcdef" {
		t.Fatalf("fallback topic: %q", got)
	}
	// Обрезка до 40 символов
	long := MakeSlug("оченьдлинноезаголовокбезпробелововсещеиещебукв", "01234567-89ab")
	if len(long) > 40+7 { // 40 + '-' + 6
		t.Fatalf("slug too long: %q (%d)", long, len(long))
	}
}

func TestLocalMidnight(t *testing.T) {
	// new Date().setHours(0,0,0,0) — полночь в локальной зоне.
	loc := time.Now().Location()
	now := time.Date(2026, 5, 15, 14, 30, 45, 0, loc)
	want := time.Date(2026, 5, 15, 0, 0, 0, 0, loc).UnixMilli()
	if got := LocalMidnight(now); got != want {
		t.Fatalf("midnight: got %d want %d", got, want)
	}
}

func TestSeasonDay(t *testing.T) {
	seasonStart := time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
	// 1 сентября 2026 — день 1
	if d := SeasonDay(time.Date(2026, 9, 1, 5, 0, 0, 0, time.UTC), seasonStart); d != 1 {
		t.Fatalf("day1: %d", d)
	}
	// 3 сентября — день 3
	if d := SeasonDay(time.Date(2026, 9, 3, 0, 1, 0, 0, time.UTC), seasonStart); d != 3 {
		t.Fatalf("day3: %d", d)
	}
	// до старта сезона — минимум 1
	if d := SeasonDay(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), seasonStart); d != 1 {
		t.Fatalf("pre-season: %d", d)
	}
}

func TestParsePagination(t *testing.T) {
	p := ParsePagination(map[string]string{"limit": "-5", "offset": "-10", "page": "0"}, 20, 100)
	if p.Limit != 20 || p.Offset != 0 || p.Page != 1 {
		t.Fatalf("negative normalize: %+v", p)
	}
	p = ParsePagination(map[string]string{"limit": "500", "page": "3"}, 20, 100)
	if p.Limit != 100 {
		t.Fatalf("max clamp: %+v", p)
	}
	p = ParsePagination(map[string]string{}, 20, 100)
	if p.Limit != 20 || p.Page != 1 {
		t.Fatalf("defaults: %+v", p)
	}
}

func TestIsUUID(t *testing.T) {
	if !IsUUID("e05664af-8bf9-4e2c-b6b0-5af16c0f04a2") {
		t.Fatal("valid uuid rejected")
	}
	if IsUUID("not-a-uuid") || IsUUID("../etc/passwd") {
		t.Fatal("invalid accepted")
	}
}
