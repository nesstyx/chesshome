// routes/auth.js — регистрация, вход, аккаунт
const crypto = require('crypto');

const {
  bcrypt,
  jwt,
  uuidv4,
  db,
  withTransaction,
  nickHasBadWord,
  normForSimilarity,
  app,
  AUTH_COOKIE_OPTS,
  limiterAuth,
  limiterRegStrict,
  bannedDevices,
  usersCache,
  rowToUser,
  getUser,
  saveUser,
  JWT_SECRET,
  RESERVED,
  onlineUsers,
  ipBanMiddleware,
  getIP,
  isLocalIP,
  isVpnOrProxy,
  rateLimit,
  loginFailStreaks,
  getLoginFailStreak,
  getUsernameLockUntil,
  bumpLoginFailStreak,
  clearLoginFailStreak,
  removeUserChatMessages,
  authMiddleware,
  sanitizeUser,
  findSocketByUsername,
} = require('../core');

const moderation = require('../moderation');
const twins = require('../twins');

// Короткая метка хеша пароля внутри JWT: после смены пароля все токены,
// выпущенные со старым паролем, невалидны (см. authMiddleware и sockets/auth.js).
const pwdTag = (hash) => crypto.createHash('sha256').update(String(hash || '')).digest('hex').slice(0, 12);

// Дата вступления в силу политики конфиденциальности 1.4
const KEEP_DELETED_FROM = Date.parse('2027-01-03T00:00:00+03:00');

module.exports = function register(app) {

// AUTH & USER API

app.post('/api/register', 
  rateLimit(limiterRegStrict, 'Слишком много регистраций с вашего IP. Попробуйте позже.'), // 1. Проверяем лимиты по IP
  ipBanMiddleware,                                                                       // 2. Проверяем черный список IP
  async (req, res) => {
    const ip = getIP(req);
    const { username, password, _hp } = req.body;
    const deviceId = req.deviceId; // из HttpOnly-cookie, а не от клиента — нельзя подделать/сменить через JS

    if (_hp && String(_hp).trim() !== '') {
      return res.json({ ok: true, message: 'Аккаунт создан.' });
    }
    if (deviceId && bannedDevices.has(deviceId))
      return res.status(403).json({ error: 'Ваше устройство заблокировано.' });

    if (!isLocalIP(ip)) {
      const vpn = await isVpnOrProxy(ip);
      if (vpn) {
        return res.status(403).json({ error: 'Регистрация через VPN, прокси или Tor запрещена. Отключите VPN и попробуйте снова.' });
      }
    }

    if (!username || !password)           return res.status(400).json({ error: 'Заполните все поля' });
    if (username.length < 3)              return res.status(400).json({ error: 'Ник минимум 3 символа' });
    if (username.length > 20)             return res.status(400).json({ error: 'Ник максимум 20 символов' });
    if (password.length < 6)             return res.status(400).json({ error: 'Пароль минимум 6 символов' });
    // bcrypt учитывает максимум 72 байта: длиннее — молча обрезается,
    // а гигантское тело рейт-лимит не спасёт (лимит запроса 2 МБ).
    if (Buffer.byteLength(password, 'utf8') > 72) return res.status(400).json({ error: 'Пароль слишком длинный (максимум 72 байта)' });
    if (!/^[a-zA-Z0-9_-]+$/.test(username)) return res.status(400).json({ error: 'Только буквы, цифры, _ и -' });
    if (RESERVED.includes(username.toLowerCase())) return res.status(400).json({ error: 'Ник зарезервирован' });
    if (nickHasBadWord(username)) return res.status(400).json({ error: 'Ник содержит запрещённые слова' });

    try {
      const existCheck = await db('SELECT id FROM users WHERE username_low = $1', [username.toLowerCase()]);
      if (existCheck.rows.length > 0) return res.status(400).json({ error: 'Пользователь уже существует' });

      const deletedCheck = await db('SELECT username_low FROM deleted_usernames WHERE username_low = $1', [username.toLowerCase()]);
      if (deletedCheck.rows.length > 0) return res.status(400).json({ error: 'Этот ник недоступен для регистрации' });

      const normNew = normForSimilarity(username);
      const clash = await db(
        `SELECT username FROM users
          WHERE translate(regexp_replace(username_low, '[-_.]', '', 'g'), 'іаеорсхв013', 'iaeopcxboie') = $1
          LIMIT 1`,
        [normNew]
      );
      if (clash.rows.length > 0) return res.status(400).json({ error: 'Ник слишком похож на уже существующий' });

      if (!isLocalIP(ip)) {
        const ipCount = await db('SELECT COUNT(*) FROM users WHERE created_from_ip = $1', [ip]);
        if (Number(ipCount.rows[0].count) >= 2)
          return res.status(429).json({ error: 'С вашего IP уже зарегистрированы аккаунты. Если вы считаете, что произошла ошибка — обратитесь в поддержку.' });
      }

      if (deviceId && !bannedDevices.has(deviceId)) {
        const devCount = await db('SELECT COUNT(*) FROM users WHERE created_device_id = $1', [deviceId]);
        if (Number(devCount.rows[0].count) >= 4)
          return res.status(429).json({ error: 'С этого устройства уже зарегистрирован аккаунт. Создание нескольких аккаунтов с одного устройства запрещено.' });
      }

      const hash = await bcrypt.hash(password, 10);
      const userData = {
        id: uuidv4(), username, email: null, passwordHash: hash,
        createdAt: Date.now(), createdFromIP: ip, createdDeviceId: deviceId || null,
        rating: 1200, gamesPlayed: 0, wins: 0, losses: 0, draws: 0,
        avatar: null, role: 'user', banned: false,
      };

      // Аккаунт создаётся сразу, без email-подтверждения. Защиту от
      // мультиаккаунтинга обеспечивают проверки выше: бан IP/устройства,
      // VPN/прокси-фильтр, лимит аккаунтов на IP и на устройство,
      // а также проверка на похожие ники.
      await saveUser(userData);
      twins.recordLogin(userData.username, ip, deviceId);   // не блокирует, ошибки глотает

      const token = jwt.sign({ userId: userData.id, username: userData.username, ph: pwdTag(userData.passwordHash) }, JWT_SECRET, { expiresIn: '7d' });
      // Токен больше не возвращается в теле ответа — только в HttpOnly cookie,
      // недоступной для чтения из JS (защита от кражи токена через XSS).
      res.cookie('ch_token', token, AUTH_COOKIE_OPTS);
      res.json({ user: sanitizeUser(userData, true) });
    } catch (err) {
      console.error('[Register]', err.message);
      return res.status(500).json({ error: 'Не удалось создать аккаунт. Попробуйте позже.' });
    }
  }
);


app.post('/api/login',
  rateLimit(limiterAuth, 'Слишком много попыток входа с вашего IP. Подождите минуту.'),
  ipBanMiddleware,
  async (req, res) => {
  try {
    const { username, password } = req.body;
    const usernameLow = (username || '').toLowerCase().trim();
    if (!usernameLow || typeof password !== 'string') return res.status(400).json({ error: 'Укажите имя и пароль' });
    // Гигантский пароль = тяжёлый bcrypt-хеш на каждый запрос — отсекаем до сравнения.
    if (Buffer.byteLength(password, 'utf8') > 1024) return res.status(401).json({ error: 'Неверное имя или пароль' });

    const loginIP = getIP(req);
    const streak = getLoginFailStreak(usernameLow, loginIP);
    if (streak >= 5) {
      const waitMin = Math.ceil((loginFailStreaks.get(usernameLow + '|' + loginIP).resetAt - Date.now()) / 60000);
      return res.status(429).json({ error: `Слишком много неудачных попыток. Попробуйте через ${Math.max(waitMin, 1)} мин.` });
    }
    // Анти-распределённый брутфорс: суммарно 30 неудач с разных IP за 15 минут
    // лочат ник для НЕВЕРНЫХ паролей. Правильный пароль проходит всегда —
    // иначе распределённый атакующий мог намеренно отключать вход жертве,
    // заваливая её ник неудачными попытками.
    const lockUntil = getUsernameLockUntil(usernameLow);
    const nickLocked = lockUntil > Date.now();

    const user = await getUser(usernameLow);
    const dummyHash = '$2b$10$C6UzMDM.H6dfI/f/IKcEeO7ZUbE0f6bB0q3oWJpSjEeJpYWcEIXOe';
    if (!user) {
      // Dummy-bcrypt: одинаковое время ответа для существующего и
      // несуществующего ника не раскрывает перебором, кто зарегистрирован.
      await bcrypt.compare(password, dummyHash).catch(() => {});
      bumpLoginFailStreak(usernameLow, loginIP);
      return res.status(401).json({ error: 'Неверное имя или пароль' });
    }
    const passwordOk = await bcrypt.compare(password, user.passwordHash);
    if (!passwordOk) {
      bumpLoginFailStreak(usernameLow, loginIP);
      if (nickLocked) {
        const waitMin = Math.ceil((lockUntil - Date.now()) / 60000);
        return res.status(429).json({ error: `Аккаунт временно защищён: слишком много неудачных попыток входа. Попробуйте через ${Math.max(waitMin, 1)} мин.` });
      }
      return res.status(401).json({ error: 'Неверное имя или пароль' });
    }
    // Бан раскрываем только после проверки пароля — до него сообщение
    // о блокировке было оракулом существования ника.
    if (user.banned) return res.status(403).json({ error: `Заблокирован: ${user.banReason || ''}` });
    clearLoginFailStreak(usernameLow, loginIP);
    twins.recordLogin(user.username, loginIP, req.deviceId);

    const token = jwt.sign({ userId: user.id, username: user.username, ph: pwdTag(user.passwordHash) }, JWT_SECRET, { expiresIn: '7d' });
    res.cookie('ch_token', token, AUTH_COOKIE_OPTS);
    res.json({ user: sanitizeUser(user, true) });
  } catch (err) {
    console.error('[Login]', err.message);
    res.status(500).json({ error: 'Внутренняя ошибка сервера при входе. Попробуйте ещё раз.' });
  }
});


app.post('/api/logout', authMiddleware, (req, res) => {
  // Рвём и сокет-сессии: cookie чистился, а Socket.IO-подключение
  // оставалось аутентифицированным до дисконнекта.
  if (req.user) {
    const { usernameToSocketId, io } = require('../core');
    const ids = usernameToSocketId.get(req.user.username.toLowerCase());
    if (ids) {
      for (const sid of [...ids]) {
        const sock = io.sockets.sockets.get(sid);
        if (sock) sock.disconnect(true);
      }
      usernameToSocketId.delete(req.user.username.toLowerCase());
    }
  }
  res.clearCookie('ch_token', { ...AUTH_COOKIE_OPTS, maxAge: undefined });
  res.json({ ok: true });
});


// GET /api/users/search ПЕРЕНЕСЕН В GO (go-service/internal/api/users.go).

app.get('/api/me', authMiddleware, async (req, res) => {
  const me = await getUser(req.user.username.toLowerCase());
  if (!me) return res.status(401).json({ error: 'Не найден' });
  res.json(sanitizeUser(me, true));
});


// Смена пароля
// Нужен текущий пароль. Неверные попытки считаются тем же счётчиком, что и
// при входе (после 5 неудач подряд — временная блокировка).
app.post('/api/account/password', authMiddleware, rateLimit(limiterAuth, 'Слишком много попыток. Подождите минуту.'), async (req, res) => {
  try {
    const { currentPassword, newPassword } = req.body || {};
    if (typeof currentPassword !== 'string' || typeof newPassword !== 'string' || !currentPassword || !newPassword)
      return res.status(400).json({ error: 'Заполните все поля' });
    if (newPassword.length < 6)
      return res.status(400).json({ error: 'Пароль минимум 6 символов' });
    if (Buffer.byteLength(newPassword, 'utf8') > 72)
      return res.status(400).json({ error: 'Пароль слишком длинный (максимум 72 байта)' });
    if (newPassword === currentPassword)
      return res.status(400).json({ error: 'Новый пароль совпадает с текущим' });

    const user = await getUser(req.user.username.toLowerCase());
    if (!user) return res.status(404).json({ error: 'Пользователь не найден' });

    const key = user.username.toLowerCase();
    const ip  = getIP(req);
    if (getLoginFailStreak(key, ip) >= 5)
      return res.status(429).json({ error: 'Слишком много неудачных попыток. Попробуйте через несколько минут.' });
    if (!await bcrypt.compare(currentPassword, user.passwordHash)) {
      bumpLoginFailStreak(key, ip);
      return res.status(401).json({ error: 'Неверный текущий пароль' });
    }
    clearLoginFailStreak(key, ip);

    user.passwordHash = await bcrypt.hash(newPassword, 10);
    await saveUser(user);

    // Все сокеты пользователя переподключатся с новым токеном (старые JWT
    // отозваны меткой ph); рвём их сразу, не дожидаясь дисконнекта.
    const { usernameToSocketId, io } = require('../core');
    const ids = usernameToSocketId.get(user.username.toLowerCase());
    if (ids) for (const sid of [...ids]) {
      const sock = io.sockets.sockets.get(sid);
      if (sock) sock.disconnect(true);
    }

    // Обновляем cookie текущей сессии (новый срок 7 дней, новая pwd-метка —
    // все прежние токены от старого пароля больше не принимаются)
    const token = jwt.sign({ userId: user.id, username: user.username, ph: pwdTag(user.passwordHash) }, JWT_SECRET, { expiresIn: '7d' });
    res.cookie('ch_token', token, AUTH_COOKIE_OPTS);
    console.log(`[Account] ${user.username} сменил пароль`);
    res.json({ ok: true });
  } catch (err) {
    console.error('[ChangePassword]', err.message);
    res.status(500).json({ error: 'Не удалось сменить пароль. Попробуйте ещё раз.' });
  }
});


// Удаление аккаунта
app.post('/api/account/delete', authMiddleware, rateLimit(limiterAuth, 'Слишком много попыток.'), async (req, res) => {
  const { password } = req.body;
  if (typeof password !== 'string' || !password) {
    return res.status(400).json({ error: 'Укажите пароль для подтверждения' });
  }

  const user = await getUser(req.user.username.toLowerCase());
  if (!user) return res.status(404).json({ error: 'Пользователь не найден' });
  if (user.role === 'admin') return res.status(403).json({ error: 'Нельзя удалить аккаунт администратора' });
  if (!await bcrypt.compare(password, user.passwordHash)) {
    return res.status(401).json({ error: 'Неверный пароль' });
  }

  try {
    await db(`
      CREATE TABLE IF NOT EXISTS deleted_usernames (
        username_low TEXT PRIMARY KEY,
        deleted_at   BIGINT NOT NULL
      )
    `);
    // До вступления в силу политики 1.4 сохраняем только ник и дату
    const keep = Date.now() >= KEEP_DELETED_FROM;
    for (const col of ['username TEXT', 'role TEXT', 'rating INTEGER', 'created_at BIGINT', 'banned BOOLEAN', 'ban_reason TEXT']) {
      await db(`ALTER TABLE deleted_usernames ADD COLUMN IF NOT EXISTS ${col}`);
    }
    await db(`INSERT INTO deleted_usernames (username_low, deleted_at, username, role, rating, created_at, banned, ban_reason)
              VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`,
      [user.username.toLowerCase(), Date.now(),
       ...(keep ? [user.username, user.role || 'user', Math.round(user.rating) || null, user.createdAt || null, !!user.banned, user.banReason || null]
                : [null, null, null, null, null, null])]);

    await withTransaction(async (client) => {
      const tableExists = async (name) => {
        const r = await client.query('SELECT to_regclass($1) AS t', [`public.${name}`]);
        return !!r.rows[0]?.t;
      };
      await client.query('DELETE FROM users WHERE id = $1', [user.id]);
      if (await tableExists('dm_messages')) {
        // Регистр в БД не нормализован (from_user хранит ник как есть) —
        // сравниваем в нижнем регистре, чтобы переписки удалялись целиком.
        await client.query('DELETE FROM dm_messages WHERE LOWER(from_user) = $1 OR LOWER(to_user) = $1', [user.username.toLowerCase()]);
      }
      if (await tableExists('dm_blocks')) {
        await client.query('DELETE FROM dm_blocks WHERE LOWER(blocker) = $1 OR LOWER(blocked) = $1', [user.username.toLowerCase()]);
      }
      if (await tableExists('follows')) {
        await client.query('DELETE FROM follows WHERE follower = $1 OR following = $1', [user.username]);
      }
      if (await tableExists('puzzle_attempts')) {
        // Колонки username в puzzle_attempts нет (только user_id) — старый
        // код с "WHERE username" абортит транзакцию после первого же запуска.
        await client.query('DELETE FROM puzzle_attempts WHERE user_id = $1', [user.id]);
      }
      if (await tableExists('reports')) {
        await client.query('DELETE FROM reports WHERE reporter = $1', [user.username]);
      }
      if (await tableExists('appeals')) {
        await client.query('DELETE FROM appeals WHERE username = $1', [user.username]);
      }
      if (await tableExists('club_members')) {
        await client.query('DELETE FROM club_members WHERE username = $1', [user.username]);
      }
    });

    // Признаки устройства чистим только после успешного commit — при
    // падении транзакции они раньше удалялись для живого аккаунта.
    // Признаки устройства после удаления живут ещё 180 дней (политика, раздел 6),
    // чтобы нельзя было обойти бан через удаление аккаунта.
    if (Date.now() < KEEP_DELETED_FROM) await twins.forgetUser(user.username);

    // Чат-история — вне транзакции (функции core, у них свои запросы)
    await removeUserChatMessages(user.username).catch(() => {});
    // Вычищаем удалённый аккаунт из клубов, турниров и их чатов
    await moderation.applyBanCascade(user.username).catch(() => {});
    usersCache.delete(user.username.toLowerCase());

    // Рвём ВСЕ сокеты пользователя и чистим cookie (раньше — один сокет,
    // а cookie оставался в браузере).
    const { usernameToSocketId, io } = require('../core');
    const ids = usernameToSocketId.get(user.username.toLowerCase());
    if (ids) for (const sid of [...ids]) {
      const sock = io.sockets.sockets.get(sid);
      if (sock) { sock.emit('account_deleted'); sock.disconnect(true); }
    }
    usernameToSocketId.delete(user.username.toLowerCase());
    res.clearCookie('ch_token', { ...AUTH_COOKIE_OPTS, maxAge: undefined });

    console.log(`[DeleteAccount] Аккаунт удалён: ${user.username}`);
    res.json({ ok: true, message: 'Аккаунт удалён' });
  } catch (err) {
    console.error('[DeleteAccount]', err.message);
    res.status(500).json({ error: 'Ошибка при удалении аккаунта. Попробуйте позже.' });
  }
});


};