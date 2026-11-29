// index.js — точка входа

// internal-bridge — внутренние эндпоинты для Go-сервиса (presence, automod,
// синхронизация кэшей). Регистрируется до routes: пути /internal/* не
// пересекаются с API, но порядок гарантирует их приоритет.
require('./internal-bridge');
require('./routes');
require('./sockets');

const { main } = require('./core');

main().catch(e => { console.error('❌ Ошибка запуска:', e); process.exit(1); });