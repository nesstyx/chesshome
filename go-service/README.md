# ChessHome Go service

Два HTTP-слушателя в одном процессе (оба — только `127.0.0.1`, наружу
отдаёт nginx):

| Порт | Env | Назначение |
| --- | --- | --- |
| `8081` | `GO_PORT` | `POST /api/rating/calculate` — Elo-расчёт для Node.js (исторический эндпоинт) |
| `8082` | `GO_API_PORT` | REST API, перенесённый из Node.js; nginx проксирует по `nginx-go-location.conf` |

## Перенесённые домены (internal/api)

| Файл | Домен | Эндпоинтов |
| --- | --- | --- |
| `changelog.go` | `/api/changelog*` | 13 |
| `blog.go`, `blog_comments.go` | `/api/blog*` | 14 |
| `news.go`, `news_comments.go` | `/api/news*`, `/api/upload` | 17 |
| `forum.go` | `/api/forum/*` | 10 |
| `devdiary.go` | `/api/dev-diary*`, `/api/admin/dev-diary-comment-ban` | 11 |
| `broadcasts.go` | `/api/broadcast*` | 12 |
| `durka.go` | `/api/durka/*` | 3 |
| `quests.go` | `/api/quests/*` | 3 |
| `stats.go` | `/api/stats` | 1 |
| `users.go` | `/api/users/*`, `/api/user/*` | 6 |
| `follow.go` | `/api/follow/*` | 8 |
| `leaderboard.go` | `/api/leaderboard` | 1 |
| `chathistory.go` | `/api/chat/history` | 1 |

Итого 100 эндпоинтов. Контракт HTTP 1:1 с Express-версией: те же пути,
методы, JSON-поля, статусы и тексты ошибок — фронтенд в `public/` не
менялся. Покрыто тестами: unit + contract (golden JSON-фигуры) + e2e
интеграционные (186 проверок против живого сервера, см.
`scripts/run-integration.sh` в корне проекта рядом с CI-инфраструктурой).

## Осталось в Node.js (по решению аудита)

Socket.IO/WebSocket целиком (игры, часы, premove, чаты, онлайн),
Stockfish-воркеры, auth (register/login/logout/пароль/удаление — bcrypt и
отзыв сессий), турниры, клубы, ЛС, админка/модерация, puzzles/storm/blind
(нужен порт chess.js), HTML-страницы и fallback-роуты.

## Совместная работа с Node

* **Общий JWT**: Node подписывает (`ch_token` HttpOnly cookie), Go
  проверяет HS256 + метку пароля `ph` — сессии полностью взаимные.
* **Presence-мост**: Go раз в 3с читает `GET /internal/presence` у Node
  (`onlineUsers`) — online-флаги в лидерборде/поиске/подписках.
* **Automod-мост**: каждое пользовательское сообщение/комментарий/пост,
  написанное через Go, отправляется в Node `POST /internal/automod/record`
  и обрабатывается движком автомодерации как раньше.
* **Sync-мост**: записи blog/news/forum зеркалируются в память Node —
  BotModerator, счётчики и админ-вкладки работают без изменений.
* Всё защищено секретом `INTERNAL_BRIDGE_SECRET` + loopback-only.
  При недоступности Node — деградация без падений.

## Запуск

```bash
cd go-service
go build -o chesshome-go .
# .env с DATABASE_URL, JWT_SECRET, INTERNAL_BRIDGE_SECRET, ... (см. server/env.example)
./chesshome-go
```

Системный юнит: `chesshome-go.service` в корне репозитория.

## Структура

```
go-service/
├── main.go                  # точка входа: rating (8081) + API (8082)
├── ratingsystem/            # Elo-расчёт (без изменений)
└── internal/
    ├── platform/            # конфиг, пул БД (pgx), JSON+gzip, rate-limiter,
    │                        # client-ip (TRUST_PROXY), CORS, secrets, middleware
    ├── auth/                # JWT/cookie/ph-метка, authMiddleware, usersCache,
    │                        # saveUser/sanitizeUser (порты из core.js)
    ├── moderation/          # modSets (banned/shadow/diary, TTL 15с),
    │                        # commentExclusions/filterVisible
    ├── bridge/              # клиент internal-моста Node (presence/automod/sync)
    ├── shared/              # parsePagination, decodeBlogField, cleanBio, slug…
    └── api/                 # доменные хендлеры + golden-тесты контрактов
```

## Зависимости

`github.com/jackc/pgx/v5` (stdlib-адаптер; раньше уже стоял в проекте),
`github.com/golang-jwt/jwt/v5`, `github.com/google/uuid`. Всё — pure Go.
