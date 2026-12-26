// http/versioned-html.js — cache-busting для /js/*.js внутри HTML
const fs = require('fs');
const path = require('path');

// SEO: index.html отдаётся по нескольким адресам — у каждого свои title и description
const INDEX_HTML = path.join(__dirname, '../../public/index.html');
const SEO = {
  '/': ['ChessHome — играть в шахматы онлайн бесплатно', 'Шахматы онлайн на ChessHome: партии с людьми и компьютером, анализ со Stockfish, задачи, турниры и клубы.'],
  '/lobby': ['Игровой зал — шахматы онлайн | ChessHome', 'Найдите соперника и сыграйте в шахматы онлайн: открытые вызовы в игровом зале ChessHome.'],
  '/editor': ['Редактор шахматной доски | ChessHome', 'Расставьте свою позицию в редакторе шахматной доски ChessHome.'],
  '/puzzles': ['Шахматные задачи онлайн | ChessHome', 'Решайте шахматные задачи по темам и поднимайтесь в рейтинге ChessHome.'],
};

function applySeo(html, urlPath) {
  const meta = SEO[urlPath];
  if (!meta) return html;
  const [title, description] = meta;
  const url = 'https://chesshome.pro' + urlPath;
  return html
    .replace(/<title>[^<]*<\/title>/, () => `<title>${title}</title>`)
    .replace(/<meta name="description"[^>]*>/, () => [
      `<meta name="description" content="${description}">`,
      `<link rel="canonical" href="${url}">`,
      `<meta property="og:type" content="website">`,
      `<meta property="og:title" content="${title}">`,
      `<meta property="og:description" content="${description}">`,
      `<meta property="og:url" content="${url}">`,
    ].join('\n  '));
}

// Cache-busting для /js/*.js внутри HTML
// Проблема, которую это решает: браузер кэширует /js/app.js на 1 час
// (см. maxAge статики ниже). HTML при этом всегда отдаётся свежим
// (no-store), но <script src="/js/app.js"> — это один и тот же URL,
// поэтому после деплоя пользователи до часа могли получать старый
// app.js, хотя страница уже новая (отсюда "ReferenceError: X is not
// defined" после обновления кода).
//
// BUILD_VERSION генерируется один раз при старте процесса. Деплой =
// перезапуск сервера => новая версия => во всех отдающихся HTML
// автоматически подставляется новый ?v=..., браузер воспринимает это
// как новый URL и гарантированно скачивает свежий файл, игнорируя
// старый закэшированный. Уже открытые у пользователей вкладки этим не
// затронуты (их не заставить перезагрузиться), но любая новая загрузка/
// обновление страницы получает актуальный код.
const BUILD_VERSION = Date.now();

// Покрывает и абсолютные /js/..., и относительные js/... (vs-computer),
// и главную таблицу стилей css/main.css. Уже версионированные URL (с ?v=)
// не трогаем.
const JS_SRC_RE = /(<script\b[^>]*\bsrc=["'])(\/?js\/[^"'?]+\.js)(["'])/g;
const CSS_SRC_RE = /(<link\b[^>]*\bhref=["'])(\/?css\/main\.css)(["'])/g;


function sendVersionedHtml(res, filePath) {
  fs.readFile(filePath, 'utf8', (err, html) => {
    if (err) return res.status(404).end();
    const v = `?v=${BUILD_VERSION}`;
    const page = path.resolve(filePath) === INDEX_HTML ? applySeo(html, res.req.path) : html;
    const versioned = page
      .replace(JS_SRC_RE, `$1$2${v}$3`)
      .replace(CSS_SRC_RE, `$1$2${v}$3`);
    res.set('Content-Type', 'text/html; charset=utf-8');
    res.send(versioned);
  });
}

module.exports = { BUILD_VERSION, JS_SRC_RE, sendVersionedHtml };