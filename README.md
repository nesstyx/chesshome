<div align="center">

<img src="public/img/logo/logo.png" alt="ChessHome" width="180">

# ChessHome 

**Modern open-source chess platform**

[Website](https://chesshome.pro)

</div>

---

## About

ChessHome is a modern online chess platform focused on both playing and building a strong community.

The project started as a small idea and has grown into a complete platform with tournaments, clubs, blogs, forums, engine analysis, puzzles, private messaging, and many other features. Development is active, and new functionality is added regularly.

---

## Features

### Play

- Online chess games
- Challenges
- Premoves
- Move arrows
- Engine analysis
- Puzzles
- Puzzle Streak
- Fast and responsive interface

### Community

- Clubs
- Forums
- Blogs
- Private messages
- Friends
- Followers
- Live online counter
- Ping widget
- Improved chat

### Tournaments

- Create and join tournaments
- Tournament pages
- Live standings

### Accounts

- Profiles
- Statistics
- Registration
- Stronger anti-multiaccount protection

### Development

- Development diary
- Frequent updates
- Continuous bug fixes

---

## Reliability

A lot of work has gone into stability and security.

- Fixed numerous gameplay and interface bugs
- Improved chat reliability
- Successfully mitigated multiple DDoS attacks
- Recovered from hardware failures
- Improved registration protection against multi-account creation
- Ongoing performance improvements

---

## Technology

- Node.js
- Express
- Go
- PostgreSQL
- Socket.IO
- Web Sokets
- JavaScript
- HTML
- CSS
- Stockfish

---

## Architecture

New backend features are being progressively written in Go, running as a
separate service alongside the existing Node.js/Express core. Both share
the same PostgreSQL database. This is an ongoing migration — most of the
platform still runs on Node.js.

### Go REST API (миграция 2026-11)

REST-домены без активных socket-сессий обслуживает Go-сервис
(`go-service/`, порт API `127.0.0.1:8082`, роутинг —
`nginx-go-location.conf`): changelog, блог (+комментарии/реакции), новости
(+ `/api/upload`), форум, dev-diary, трансляции (+ приём PGN), «дурка»,
квесты, `/api/stats`, лидерборд, профили и поиск пользователей (`/api/users/*`,
`/api/user/*`), подписки (`/api/follow/*`), история общего чата
(`/api/chat/history`).

Осталось в Node.js: Socket.IO/WebSocket целиком (игры, часы, чаты, онлайн),
auth (register/login/logout/смена пароля/удаление аккаунта), турниры, клубы,
ЛС, админка и модерация, задачи/Puzzle Storm/Blind, HTML-страницы.

**Авторизация общая**: Node выпускает JWT (HS256, `ch_token` cookie),
Go проверяет те же токены и ту же метку пароля (`ph`) — сессия
работает в обоих бэкендах без изменений для фронтенда.

**Мост Node ↔ Go** (`server/internal-bridge.js` + `INTERNAL_BRIDGE_SECRET`):
presence-список (online-флаги), события автомодерации (`moderation.record`),
зеркалирование записей в кэши Node — BotModerator и админ-вкладки видят
контент из Go как раньше. При недоступности Node сайт продолжает работать
(деградация: online=false, без automod-флагов).

Схема БД для changelog/broadcast/deleted_usernames создают оба сервиса
идемпотентно при старте.

---

## Getting Started (for linux)

Clone the repository.

```bash
git clone https://github.com/ChupikPupik/ChessHome.git
cd ChessHome
```

Install dependencies.

```bash
npm install
```

Create a `.env` file.

```env
DATABASE_URL=postgres://username:password@localhost:5432/chesshome
PORT=3000
```

Run the server.

```bash
npm start
```
---
## Getting Started (for windows)

Clone the repository.

```bash
git clone https://github.com/ChupikPupik/ChessHome.git
cd ChessHome
```

Install dependencies.         

```bash
npm install
```

Rename the file `/server/env.example` to `.env` and move it to the project root.

Run the migration script:

```bash
node migrations/migrate.js
```

Run the server.

```bash
npm start
```
---

## Roadmap

- More social features
- Better tournament system
- Mobile improvements
- More chess variants
- Performance optimizations
- Additional moderation tools

---

## Contributing

Pull requests, bug reports, and feature suggestions are welcome.

---

## License

ChessHome is licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)**.

This means anyone can study, modify, and redistribute the project, but if they run a modified version as an online service, they must also make the source code of those modifications available under the same license.

---

<div align="center">

Built by **nesstyx**

</div>
