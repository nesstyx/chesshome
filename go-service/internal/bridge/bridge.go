// Package bridge — связь Go → Node.js.
//
// Часть состояния сайта живёт в памяти Node (online-список, движок
// автомодерации, кэши forum/blog/news для BotModerator). После переноса
// REST-доменов в Go это состояние должно продолжать обновляться, поэтому
// Go дергает внутренние эндпоинты Node (/internal/*, только loopback,
// закрытый ключом INTERNAL_BRIDGE_SECRET):
//
//	GET  /internal/presence            — кто онлайн (опрос раз в 3с)
//	POST /internal/automod/record      — событие для автомодерации
//	POST /internal/sync/...            — зеркалирование записей в кэши Node
//
// Если Node недоступен, всё деградирует мягко: online=false, события
// автомодерации просто не создаются — сайт продолжает работать.
package bridge

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"sync"
	"time"
)

type Client struct {
	nodeURL string
	secret  string
	http    *http.Client
	enabled bool
	// Ограничение числа параллельных горутин доставки автомод-событий.
	automodSem chan struct{}
	// Очередь синхронизации кэшей Node (syncAsync).
	syncSem chan struct{}

	mu       sync.RWMutex
	online   map[string]bool // username (исходный регистр) -> true
	onlineTS time.Time
}

func New(nodeURL, secret string) *Client {
	c := &Client{
		nodeURL:    nodeURL,
		secret:     secret,
		http:       &http.Client{Timeout: 3 * time.Second},
		enabled:    secret != "",
		online:     map[string]bool{},
		automodSem: make(chan struct{}, 64),
		syncSem:    make(chan struct{}, 128),
	}
	if !c.enabled {
		log.Println("[bridge] INTERNAL_BRIDGE_SECRET не задан: presence-мост и синхронизация кэшей Node отключены")
	}
	return c
}

func (c *Client) post(path string, payload any) bool {
	if !c.enabled {
		return false
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, c.nodeURL+path, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-internal-key", c.secret)
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	// Дочитываем тело до конца: невычитанное тело мешает переиспользованию
	// keep-alive соединения (каждый POST занимал новый коннект).
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// ── Presence ────────────────────────────────────────────────────────

func (c *Client) fetchPresence() {
	if !c.enabled {
		return
	}
	req, err := http.NewRequest(http.MethodGet, c.nodeURL+"/internal/presence", nil)
	if err != nil {
		return
	}
	req.Header.Set("x-internal-key", c.secret)
	resp, err := c.http.Do(req)
	if err != nil {
		return
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var out struct {
		Users []string `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return
	}
	set := make(map[string]bool, len(out.Users))
	for _, u := range out.Users {
		if u != "" {
			set[u] = true
		}
	}
	c.mu.Lock()
	c.online = set
	c.onlineTS = time.Now()
	c.mu.Unlock()
}

// StartPresencePoller — фоновый опрос каждые 3 секунды.
func (c *Client) StartPresencePoller(stop <-chan struct{}) {
	c.fetchPresence()
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				c.fetchPresence()
			case <-stop:
				return
			}
		}
	}()
}

// IsOnline — точное сравнение как onlineUsers.has(username) в Node
// (регистр сохраняется Node-стороной). Список старше 15 секунд считается
// протухшим: при недоступности Node последний снапшот «онлайна» раньше
// жил вечно и закрытый час назад браузер оставался «онлайн».
func (c *Client) IsOnline(username string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if time.Since(c.onlineTS) > 15*time.Second {
		return false
	}
	return c.online[username]
}

// ── Automod ─────────────────────────────────────────────────────────

type AutomodEvent struct {
	Username string `json:"username"`
	Channel  string `json:"channel"`
	Text     string `json:"text"`
	Target   string `json:"target,omitempty"`
}

// AutomodRecord — moderation.record(...) на стороне Node. Никогда не
// блокирует и не ломает запрос (автомод — вспомогательный канал).
// Отправка асинхронная: раньше зависший Node добавлял до 3 секунд
// латентности каждому создающему запросу (комментарии/посты). Очередь
// ограничена — при переполнении события отбрасываются с записью в лог.
func (c *Client) AutomodRecord(ev AutomodEvent) {
	if !c.enabled {
		return
	}
	select {
	case c.automodSem <- struct{}{}:
		go func() {
			defer func() { <-c.automodSem }()
			if !c.post("/internal/automod/record", ev) {
				log.Printf("[bridge] automod record не доставлен (%s)", ev.Channel)
			}
		}()
	default:
		log.Printf("[bridge] automod record отброшен: очередь полна (%s)", ev.Channel)
	}
}

// ── Синхронизация кэшей Node (BotModerator, filterVisible-источники) ──
// Асинхронно через ограниченную очередь: синхронный POST с таймаутом 3с
// после записи в БД задерживал ответ пользователю, а при недоступном Node
// событие терялось без повтора.

func (c *Client) syncAsync(path string, payload any) {
	if !c.enabled {
		return
	}
	select {
	case c.syncSem <- struct{}{}:
		go func() {
			defer func() { <-c.syncSem }()
			// Три попытки с нарастающим интервалом.
			for i := 0; i < 3; i++ {
				if c.post(path, payload) {
					return
				}
				time.Sleep(time.Duration(i+1) * 500 * time.Millisecond)
			}
			log.Printf("[bridge] sync %s не доставлен", path)
		}()
	default:
		log.Printf("[bridge] sync %s отброшен: очередь полна", path)
	}
}

// SyncUserInvalidate — сброс usersCache(username) в Node после точечного
// UPDATE в Go (emoji/bio): иначе вечный кэш Node затирал правки при
// следующем saveUser().
func (c *Client) SyncUserInvalidate(username string) {
	c.syncAsync("/internal/sync/user-invalidate", map[string]any{"username": username})
}

func (c *Client) SyncBlogPost(post any) {
	c.syncAsync("/internal/sync/blog-post", map[string]any{"post": post})
}
func (c *Client) SyncBlogPostDeleted(id string) {
	c.syncAsync("/internal/sync/blog-post-deleted", map[string]any{"id": id})
}
func (c *Client) SyncNewsPost(post any) {
	c.syncAsync("/internal/sync/news-post", map[string]any{"post": post})
}
func (c *Client) SyncNewsPostDeleted(id string) {
	c.syncAsync("/internal/sync/news-post-deleted", map[string]any{"id": id})
}
func (c *Client) SyncForumThread(t any) {
	c.syncAsync("/internal/sync/forum-thread", map[string]any{"thread": t})
}
func (c *Client) SyncForumThreadDeleted(id string) {
	c.syncAsync("/internal/sync/forum-thread-deleted", map[string]any{"id": id})
}
func (c *Client) SyncForumReply(r any) {
	c.syncAsync("/internal/sync/forum-reply", map[string]any{"reply": r})
}
func (c *Client) SyncForumReplyDeleted(id string) {
	c.syncAsync("/internal/sync/forum-reply-deleted", map[string]any{"id": id})
}
