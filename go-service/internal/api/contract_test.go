// contract_test.go — golden-тесты JSON-фигур, которые видит фронтенд:
// точные имена полей в том же порядке значимости, что у Express.
package api

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"chesshome-go/internal/auth"
	"chesshome-go/internal/platform"
)

func assertJSONKeys(t *testing.T, v any, wantKeys []string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not a JSON object: %v", err)
	}
	got := make([]string, 0, len(m))
	for k := range m {
		got = append(got, k)
	}
	if len(got) != len(wantKeys) {
		t.Fatalf("keys mismatch:\n got: %v\nwant: %v", got, wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing key %q in %v", k, got)
		}
	}
}

// blogSanitize(p,false): id,title,author,status,views,likes,community,createdAt,updatedAt
func TestBlogSanitizeListShape(t *testing.T) {
	p := BlogPost{ID: "1", Title: "T", Author: "A", Status: "published", Views: 3, Likes: 1, Community: true, CreatedAt: 111}
	assertJSONKeys(t, blogSanitize(p, false), []string{
		"id", "title", "author", "status", "views", "likes", "community", "createdAt", "updatedAt",
	})
	// withBody=true добавляет body
	assertJSONKeys(t, blogSanitize(p, true), []string{
		"id", "title", "author", "status", "views", "likes", "community", "createdAt", "updatedAt", "body",
	})
}

// newsSanitize: id,title,author,status,cover,views,likes,dislikes,createdAt,updatedAt
func TestNewsSanitizeShape(t *testing.T) {
	p := NewsPost{ID: "1", Title: "T", Author: "A", Status: "published", Cover: "", Views: 0, Likes: 0, Dislikes: 0, CreatedAt: 5}
	assertJSONKeys(t, newsSanitize(p, false), []string{
		"id", "title", "author", "status", "cover", "views", "likes", "dislikes", "createdAt", "updatedAt",
	})
}

// sanitizeUser — контракт из core.js (view профиля).
func TestSanitizeUserShape(t *testing.T) {
	u := &auth.User{
		ID: "u1", Username: "Vasya", Rating: 1500, GamesPlayed: 5, Wins: 3, Losses: 1, Draws: 1,
		CreatedAt: 123, Role: "user", Emoji: "😎", Bio: "bio",
		// puzzle-поля не заданы — проверяем дефолты (в Node: ?? 1200 / ?? 0 / ?? 0)
	}
	m := auth.SanitizeUser(u, false)
	assertJSONKeys(t, m, []string{
		"id", "username", "rating", "gamesPlayed", "wins", "losses", "draws",
		"createdAt", "avatar", "role", "banned", "banReason",
		"puzzle_rating", "puzzle_solved", "puzzle_attempted", "emoji", "bio",
		"fshrRating", "fideRating", "vip", "vipUntil", "badges",
	})
	// значения по умолчанию — как в Node
	if m["puzzle_rating"] != 1200 || m["puzzle_solved"] != 0 || m["puzzle_attempted"] != 0 {
		t.Fatalf("puzzle defaults: %v", m)
	}
	if m["emoji"] != "😎" || m["banned"] != false || m["vip"] != false {
		t.Fatalf("basic values: %v", m)
	}
	badges, ok := m["badges"].([]auth.Badge)
	if !ok || len(badges) != 0 {
		t.Fatalf("badges default empty: %v", m["badges"])
	}
}

// mapEntry чейнжлога: id,title,author,publishedAt,updatedAt,views,comments,reactions,myEmoji
func TestChangelogEntryShape(t *testing.T) {
	row := changelogEntryRow{ID: "e1", Title: "Сентябрь", Author: "chesshome", PublishedAt: 1, Views: 2, Comments: 0}
	e := changelogMapEntry(row, map[string]map[string]int{"e1": {"👍": 3}}, map[string]string{"e1": ""})
	assertJSONKeys(t, e, []string{
		"id", "title", "author", "publishedAt", "updatedAt", "views", "comments", "reactions", "myEmoji",
	})
	if e["updatedAt"] != nil {
		t.Fatal("null updatedAt expected")
	}
}

// pgnMeta — паритет с байт-в-байт логикой broadcasts.js.
func TestPgnMeta(t *testing.T) {
	pgn := `[Event "FIDE WGP"]
[Result "1-0"]
[White "Marta"]
[Black "Anna"]

1. e4 e5 [%clk 0:03:00] 2. Nf3 [%clk 0:02:59] 1-0
`
	result, white, black, plies := pgnMeta(pgn)
	if result != "1-0" || white != "Marta" || black != "Anna" {
		t.Fatalf("tags: %s %s %s", result, white, black)
	}
	// F-90: полуходы считаются по SAN-токенам (e4 e5 Nf3 = 3), а не по
	// количеству тегов [%clk] — часы не обязательны для каждого хода.
	if plies != 3 {
		t.Fatalf("plies: %d", plies)
	}
	// Fallback: PGN без [%clk] — SAN-токены
	pgn2 := `[Result "*"]

1. d4 Nf6 2. c4 *
`
	_, _, _, plies2 := pgnMeta(pgn2)
	if plies2 != 3 {
		t.Fatalf("plies fallback: %d", plies2)
	}
}

func TestBroadcastStatus(t *testing.T) {
	ts := time.Now().UnixMilli()
	if st := broadcastStatus(nil, ts+60000, ""); st != "upcoming" {
		t.Fatalf("upcoming: %s", st)
	}
	if st := broadcastStatus(nil, ts-60000, ""); st != "pending" {
		t.Fatalf("pending: %s", st)
	}
	upd := ts - 60*1000
	if st := broadcastStatus(&upd, 0, "*"); st != "live" {
		t.Fatalf("live: %s", st)
	}
	old := ts - 20*60*1000
	if st := broadcastStatus(&old, 0, "*"); st != "paused" {
		t.Fatalf("paused: %s", st)
	}
	if st := broadcastStatus(&old, 0, "1-0"); st != "finished" {
		t.Fatalf("finished: %s", st)
	}
}

func TestTournamentStatus(t *testing.T) {
	mk := func(status string) map[string]any { return map[string]any{"status": status} }
	if st := tournamentStatus(nil, 0); st != "pending" {
		t.Fatalf("empty: %s", st)
	}
	if st := tournamentStatus([]map[string]any{mk("live"), mk("finished")}, 0); st != "live" {
		t.Fatalf("live priority: %s", st)
	}
	if st := tournamentStatus([]map[string]any{mk("finished"), mk("finished")}, 0); st != "finished" {
		t.Fatalf("all finished: %s", st)
	}
	if st := tournamentStatus([]map[string]any{mk("paused"), mk("finished")}, 0); st != "paused" {
		t.Fatalf("paused: %s", st)
	}
	if st := tournamentStatus([]map[string]any{mk("upcoming"), mk("pending")}, 0); st != "upcoming" {
		t.Fatalf("upcoming: %s", st)
	}
}

func TestExtractRoundID(t *testing.T) {
	cases := map[string]string{
		"https://lichess.org/broadcast/slug/round/abc123#boards": "abc123",
		"https://lichess.org/broadcast/x/rd9876/":                "rd9876",
		"https://lichess.org/broadcast/a/b/notanid!":             "",
	}
	for in, want := range cases {
		if got := extractRoundID(in); got != want {
			t.Fatalf("extract %q → %q, want %q", in, got, want)
		}
	}
}

func TestSniffImageExt(t *testing.T) {
	// JPEG magic
	if sniffImageExt([]byte{0xFF, 0xD8, 0xFF, 0xE0}) != ".jpg" {
		t.Fatal("jpeg")
	}
	// PNG
	if sniffImageExt([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A}) != ".png" {
		t.Fatal("png")
	}
	// GIF
	if sniffImageExt([]byte("GIF89a")) != ".gif" {
		t.Fatal("gif")
	}
	// WEBP: RIFF....WEBP
	webp := []byte{'R', 'I', 'F', 'F', 0, 0, 0, 0, 'W', 'E', 'B', 'P', 0}
	if sniffImageExt(webp) != ".webp" {
		t.Fatal("webp")
	}
	// RIFF без WEBP-метки → не изображение
	if sniffImageExt([]byte("RIFF0000WAVE----")) != "" {
		t.Fatal("riff-but-not-webp")
	}
}

// jsNumber — семантика Number() в JS для publishedAt/startsAt.
func TestJsNumber(t *testing.T) {
	v, ok := jsNumber("")
	if !ok || v != 0 {
		t.Fatal("Number('') === 0")
	}
	if _, ok := jsNumber("abc"); ok {
		t.Fatal("Number('abc') === NaN")
	}
	v, _ = jsNumber(" 42 ")
	if v != 42 {
		t.Fatalf("Number(' 42 ') === 42, got %v", v)
	}
	v, _ = jsNumber(float64(7.5))
	if v != 7.5 {
		t.Fatal("number passthrough")
	}
}

func TestNullableRating(t *testing.T) {
	// '' → null; undefined → null; число строкой — ошибка (Node typeof check)
	if p, ok := nullableRating(""); !ok || p != nil {
		t.Fatal("empty string → null")
	}
	if p, ok := nullableRating(nil); !ok || p != nil {
		t.Fatal("undefined → null")
	}
	if _, ok := nullableRating("1234"); ok {
		t.Fatal("string rating must be invalid (Node: typeof !== 'number')")
	}
	if p, ok := nullableRating(float64(2700)); !ok || *p != 2700 {
		t.Fatal("valid rating")
	}
	if _, ok := nullableRating(float64(4001)); ok {
		t.Fatal(">4000 must be invalid")
	}
}

// catch-all: неизвестный /api/* в Go отвечает теми же текстами, что Node.
func TestAPINotFoundParity(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/unknown-path", nil)
	platform.APINotFound(rec, req)
	if rec.Code != 404 || !reflect.DeepEqual(jsonBody(t, rec), map[string]any{"error": "Не найдено"}) {
		t.Fatalf("GET fallback: %d %s", rec.Code, rec.Body.String())
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/api/unknown-path", nil)
	platform.APINotFound(rec2, req2)
	if rec2.Code != 404 || !reflect.DeepEqual(jsonBody(t, rec2), map[string]any{"error": "Эндпоинт не найден"}) {
		t.Fatalf("POST fallback: %d %s", rec2.Code, rec2.Body.String())
	}
}

func jsonBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("bad json: %v — %s", err, rec.Body.String())
	}
	return m
}

func intPtr(v int) *int { return &v }
