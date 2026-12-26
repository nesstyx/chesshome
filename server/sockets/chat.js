// sockets/chat.js — глобальный чат: анти-спам, фильтры, автобаны

const {
  uuidv4,
  parseCookieHeader,
  bannedIPs,
  bannedDevices,
  saveBanToDB,
  usersCache,
  isVip,
  getUser,
  saveUser,
  globalChat,
  saveChatMsg,
  saveChatBan,
  io,
  removeUserChatMessages,
  findSocketByUsername,
  db,
  emitToAdmins,
  verifyDeviceCookie,
} = require('../core');

const moderation = require('../moderation');

// Фильтр глобального чата
// Та же логика, что уже используется на клиенте (app.js:containsBadWords).
const MAT_WORDS_CHAT = [
  'блять','блядь','бля','пиздец','пизда','пизду','пизды',
  'сука','сучка','хуй','хуе','хер',
  'ебать','ебал','ебан','ебаный','ебло','еблан','ебуч','заеб','выеб',
  'нахуй','нахер','похуй','похер',
  'гандон','долбоеб','долбоёб','далбаеб','далбоеб','далбоёб','мудак',
  'шлюха','шлюх','шалава','проститутка',
  'соси','сосать','отсоси','сраный','обосранный','пздц',
  'fuck','fucking','bitch','asshole','dick','shit',
];
// Спам/казино/ссылки. Ссылки и бренды букмекерских контор ищем в свёрнутой
// строке (ловим обход пробелами/точками), но ТОЛЬКО как явные маркеры
// (домены с разделителем, «1xbet» целиком): голые подстроки 'bet'/'tme'/
// 'http' ловили «better», «let me play», «statement» и прочие безобидные
// слова — за них мгновенно выдавался пермабан.
const SPAM_WORDS_CHAT = [
  'казино','casino','букмекер',
  '1xbet','melbet','parimatch','fonbet','aviator',
  'джекпот','промокод','фриспины','freespin',
  'договорнойматч','легкиеденьги',
];
// Триггеры ссылок — строгие маркеры с разделителем/протоколом, а не подстроки.
const URL_TRIGGERS_RE = /(https?:\/\/|www\.|t\.me\/|telegram\.me\/|discord\.gg\/|discord\.com\/invite\/|vk\.com\/|instagram\.com\/|tiktok\.com\/)/i;
function normalizeChatWord(text) {
  return text.toLowerCase().replace(/ё/g, 'е').replace(/[@]/g, 'a').replace(/[0]/g, 'o')
    .replace(/[3]/g, 'e').replace(/[1!]/g, 'i').replace(/9/g, 'я').replace(/6/g, 'б').replace(/4/g, 'ч');
}
function normalizeChatCollapsed(text) {
  return normalizeChatWord(text).replace(/\s+/g, '').replace(/[^a-zа-я0-9]/gi, '');
}
function chatMessageHasBadWords(text) {
  const collapsed = normalizeChatCollapsed(text);
  if (SPAM_WORDS_CHAT.some(w => collapsed.includes(normalizeChatCollapsed(w)))) return true;
  // Короткие корни (3 буквы и меньше, типа "бля","хер") ловим ТОЛЬКО как
  // начало слова — иначе поймаем "рубля","сабля","херсон" и подобные ни
  // при чём не виноватые слова. Более длинные однозначные корни ищем
  // где угодно внутри слова — это по-прежнему ловит приставочные формы.
  const tokens = normalizeChatWord(text).replace(/[^a-zа-я0-9\s]/gi, '').split(/\s+/).filter(Boolean);
  return MAT_WORDS_CHAT.some(rawWord => {
    const word = normalizeChatWord(rawWord).replace(/[^a-zа-я0-9]/gi, '');
    if (!word) return false;
    // "хер" отдельно — только точное совпадение слова целиком, иначе
    // ловит "Херсон", "херувим" и подобные слова.
    if (word === 'хер') return tokens.includes(word);
    if (word.length <= 3) return tokens.some(t => t.startsWith(word));
    return tokens.some(t => t.includes(word));
  });
}


module.exports = function registerChat(socket, socketIP) {
  const { newbieBlock } = require('../newbie');

  socket.on('global_chat', async ({ message }) => {
    if (!socket.username) return;
    const text = (typeof message === 'string' ? message : '').trim().slice(0, 300); if (!text) return;
    const now = Date.now();

    // Анти-спам-счётчики проверяем СИНХРОННО и ДО await getUser.
    if (!socket._chatMsgs) socket._chatMsgs = [];
    socket._chatMsgs = socket._chatMsgs.filter(t => now - t < 10000); socket._chatMsgs.push(now);
    if (socket._chatMsgs.length > 10) { socket.emit('error', 'Вы временно отключены за спам в чате'); socket.disconnect(); return; }
    if (socket._chatMsgs.length > 5) { socket.emit('error', 'Слишком много сообщений. Притормози!'); return; }
    if (socket._lastChatAt && now - socket._lastChatAt < 1500) { socket.emit('error', 'Не так быстро!'); return; }
    socket._lastChatAt = now;

    const _lowName = socket.username.toLowerCase();
    let user = await getUser(_lowName);

    // Источник истины по бану — БД, а не кэш: если бан выставили в обход кэша
    // (прямой UPDATE / другой объект), кэш ещё хранит banned=false.
    try {
      const fr = await db('SELECT banned, ban_reason, shadow_banned FROM users WHERE username_low = $1', [_lowName]);
      const row = fr.rows[0];
      if (!row) user = null;
      else if (user) {
        user.banned = !!row.banned;
        user.banReason = row.ban_reason || null;
        user.shadowBanned = !!row.shadow_banned;
      }
    } catch (e) { console.error('[global_chat ban recheck]', e.message); }

    // Device-id сверяем по HMAC-подписи (как в HTTP-мидлвари core.js):
    // раньше сравнивалось сырое значение cookie (id.подпись) со «слепым» id из
    // device_bans — бан устройства физически не мог сработать.
    const _devId = verifyDeviceCookie(parseCookieHeader(socket.handshake.headers.cookie).ch_device_id);
    if (!user || user.banned || bannedIPs.has(socketIP) || (_devId && bannedDevices.has(_devId))) {
      socket.emit('banned', { reason: user?.banReason || 'Аккаунт заблокирован' });
      const _all = findSocketByUsername(socket.username);
      if (_all) _all.disconnect(); else socket.disconnect(true);
      return;
    }

    const wait = newbieBlock(user);
    if (wait) { socket.emit('error', wait); return; }

    // Чат-бан на время (хранится в global.chatBans: username_low -> timestamp окончания)
    if (!global.chatBans) global.chatBans = new Map();
    {
      const unbanAt = global.chatBans.get(_lowName);
      if (unbanAt && unbanAt > now) {
        const minsLeft = Math.ceil((unbanAt - now) / 60000);
        socket.emit('chat_banned', { until: unbanAt });
        socket.emit('error', `Вы забанены в чате ещё ${minsLeft} мин. Читайте правила платформы.`);
        return;
      } else if (unbanAt) { global.chatBans.delete(_lowName); }
    }

    // Автомодерация не трогает админов: раньше ссылку (даже на сам сайт)
    // от админа自动ика карала пермабаном.
    const isAdmin = user?.role === 'admin';

    // Эскалация мьютов вместо мгновенного пермабана: 15 → 60 → 1440 минут.
    // Пермабан — только решение модерации через админку.
    const autoMute = async (reason) => {
      console.warn(`[ChatAutoMute] ${socket.username} — ${reason}`);
      if (!global.chatStrikes) global.chatStrikes = new Map();
      const strikes = (global.chatStrikes.get(_lowName) || 0) + 1;
      global.chatStrikes.set(_lowName, strikes);
      const minutes = strikes >= 3 ? 1440 : strikes === 2 ? 60 : 15;
      const until = Date.now() + minutes * 60 * 1000;
      if (!global.chatBans) global.chatBans = new Map();
      global.chatBans.set(_lowName, until);
      saveChatBan(_lowName, until).catch(() => {});
      socket.emit('error', `Вы замучены в чате на ${minutes} мин. Причина: ${reason}`);
      emitToAdmins('anticheat_alert', { username: socket.username, message: `🔇 Автомьют ${minutes} мин: ${socket.username} — ${reason}` }).catch(() => {});
    };

    if (!isAdmin) {
      if (URL_TRIGGERS_RE.test(text)) { await autoMute('реклама/ссылки в чате'); return; }
      if (chatMessageHasBadWords(text)) { await autoMute('запрещённые слова'); return; }
    }

    if (socket._lastChatMsg === text) {
      socket._dupCount = (socket._dupCount || 0) + 1;
      if (!isAdmin && socket._dupCount >= 3) { await autoMute('флуд (дублирование)'); return; }
      socket.emit('error', 'Не повторяйся'); return;
    }
    socket._lastChatMsg = text; socket._dupCount = 0;
    moderation.record({ username: socket.username, channel: 'global-chat', text });

    const msg = { id: uuidv4(), username: socket.username, message: text, role: user?.role === 'admin' ? 'admin' : 'user', timestamp: now, emoji: user.emoji || '', vip: isVip(user) };

    if (user.shadowBanned) {
      msg.shadowHidden = true;
      globalChat.push(msg); if (globalChat.length > 500) globalChat.shift();
      socket.emit('global_chat', msg);
      emitToAdmins('global_chat', msg).catch(() => {});
      try { await saveChatMsg(msg); } catch (e) { console.error('[Chat save]', e.message); }
      return;
    }

    globalChat.push(msg); if (globalChat.length > 500) globalChat.shift();
    io.emit('global_chat', msg);
    // Сообщение сохраняем в БД ДО/параллельно с рассылкой и await'им: иначе при
    // падении БД сообщение уже разошлось в реальном времени, но в историю не
    // попало — после рестарта сервера «исчезает» из загруженной истории.
    try { await saveChatMsg(msg); } catch (e) { console.error('[Chat save]', e.message); }
  });
}

// Фильтр используется также чатом зрителей ChessHome TV (server/tv.js)
module.exports.chatMessageHasBadWords = chatMessageHasBadWords;
module.exports.URL_TRIGGERS_RE = URL_TRIGGERS_RE;