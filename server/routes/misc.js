// routes/misc.js — онлайн, пинг, вызовы, общий чат (GET)
// Лидерборд /api/leaderboard ПЕРЕНЕСЕН В GO (go-service/internal/api/leaderboard.go).

const {
  jwt,
  app,
  getAuthToken,
  usersCache,
  isVip,
  getUser,
  globalChat,
  JWT_SECRET,
  onlineUsers,
  pendingChallenges,
} = require('../core');

module.exports = function register(app) {

app.get('/api/online',       (req, res) => res.json({ count: onlineUsers.size }));
app.get('/api/players', (req, res) => res.json({ playercount: onlineUsers.size }));

app.all('/api/ping',         (req, res) => res.status(200).end());

app.get('/api/online/users', (req, res) => {
  const list = [...onlineUsers].map(username => {
    const u = usersCache.get(username.toLowerCase());
    // Поля, по которым сортирует и рисует online.html: games_played и
    // puzzle-метрики раньше отсутствуют — сортировка «по задачам/партиям»
    // не работала вовсе.
    return u ? {
      username: u.username, rating: u.rating, role: u.role || 'user', vip: isVip(u),
      games_played: u.gamesPlayed || 0,
      puzzles_rating: u.puzzle_rating ?? 1200,
      puzzles_solved: u.puzzle_solved ?? 0,
    } : { username, rating: null, role: 'user', vip: false, games_played: 0, puzzles_rating: 1200, puzzles_solved: 0 };
  }).sort((a, b) => {
    if (a.role === 'admin' && b.role !== 'admin') return -1;
    if (b.role === 'admin' && a.role !== 'admin') return 1;
    return a.username.localeCompare(b.username);
  });
  res.json(list);
});


// QUESTS API (Сезон 2)


// socketId — внутренний идентификатор сокета игрока, наружу не отдаётся
// (валидация личных вызовов теперь серверная, см. sockets/challenges.js).
app.get('/api/challenges', (req, res) => res.json(
  pendingChallenges
    .filter(c => Date.now() - c.createdAt < 60000)
    .map(c => ({ id: c.id, from: c.from, timeControl: c.timeControl, color: c.color, rated: c.rated, createdAt: c.createdAt }))
));

app.get('/api/chat', async (req, res) => {
  const limit = parseInt(req.query.limit) || 50;
  const auth = getAuthToken(req);
  let callerUsername = null;
  if (auth) { try { callerUsername = jwt.verify(auth, JWT_SECRET).username.toLowerCase(); } catch {} }
  let isAdmin = false;
  if (callerUsername) {
    const caller = await getUser(callerUsername);
    isAdmin = caller?.role === 'admin';
  }
  // Сообщения теневого бана видит только сам автор и админы — для всех
  // остальных они как будто никогда не отправлялись (см. socket-хендлер
  // global_chat в sockets.js).
  const visible = globalChat.filter(m => {
    if (!m.shadowHidden) return true;
    return isAdmin || (callerUsername && callerUsername === m.username.toLowerCase());
  });
  res.json(visible.slice(-limit));
});


// Admin API
};
