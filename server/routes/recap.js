// routes/recap.js — статистика года для /recap-2026.html (только своя)
const { db, app, authMiddleware, path, sendVersionedHtml } = require('../core');

// Границы года по Москве
const FROM = Date.parse('2026-01-01T00:00:00+03:00');
const TO = Date.parse('2027-01-01T00:00:00+03:00');
const cache = new Map(); // username -> { at, data }

module.exports = function register(app) {
// короткая ссылка без .html
app.get('/recap-2026', (req, res) => {
  sendVersionedHtml(res, path.join(__dirname, '../../public/recap-2026.html'));
});

app.get('/api/recap/2026', authMiddleware, async (req, res) => {
  const me = req.user.username;
  res.set('Cache-Control', 'private, no-store');
  const hit = cache.get(me);
  if (hit && Date.now() - hit.at < 10 * 60 * 1000) return res.json(hit.data);

  // Партии игрока за год: соперник, исход и число его собственных ходов
  const mine = `
    WITH g AS (
      SELECT CASE WHEN white = $1 THEN black ELSE white END AS rival,
             CASE WHEN result = 'draw' THEN 'd'
                  WHEN (result = 'white') = (white = $1) THEN 'w' ELSE 'l' END AS r,
             (COALESCE(jsonb_array_length(NULLIF(moves::text, 'null')::jsonb), 0)
               + CASE WHEN white = $1 THEN 1 ELSE 0 END) / 2 AS my_moves
      FROM games
      WHERE (white = $1 OR black = $1) AND result IN ('white', 'black', 'draw')
        AND ended_at >= $2 AND ended_at < $3
    )`;
  const counts = `COUNT(*)::int AS games,
    COUNT(*) FILTER (WHERE r = 'w')::int AS wins,
    COUNT(*) FILTER (WHERE r = 'd')::int AS draws,
    COUNT(*) FILTER (WHERE r = 'l')::int AS losses`;
  const args = [me, FROM, TO];

  const [total, rival, dms, chat, clubs] = await Promise.all([
    db(`${mine} SELECT ${counts}, COALESCE(SUM(my_moves), 0)::int AS moves FROM g`, args),
    db(`${mine} SELECT rival AS name, ${counts} FROM g GROUP BY rival ORDER BY games DESC, rival LIMIT 1`, args),
    db('SELECT COUNT(*)::int AS n FROM dm_messages WHERE from_user = $1 AND ts >= $2 AND ts < $3',
      [me, new Date(FROM).toISOString(), new Date(TO).toISOString()]),
    db('SELECT COUNT(*)::int AS n FROM chat_messages WHERE username = $1 AND timestamp >= $2 AND timestamp < $3', args),
    // Даты вступления в клуб в базе нет, поэтому считаем все текущие клубы
    db('SELECT COUNT(*)::int AS n FROM clubs WHERE members::jsonb ? $1', [me]),
  ]);

  const data = {
    name: me,
    ...total.rows[0],
    rival: rival.rows[0] || null,
    dms: dms.rows[0].n,
    chat: chat.rows[0].n,
    clubs: clubs.rows[0].n,
  };
  if (cache.size > 5000) cache.clear();
  cache.set(me, { at: Date.now(), data });
  res.json(data);
});
};