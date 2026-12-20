// index.js — точка входа

// internal-bridge — внутренние эндпоинты для Go-сервиса (presence, automod,
// синхронизация кэшей). Регистрируется до routes: пути /internal/* не
// пересекаются с API, но порядок гарантирует их приоритет.
require('./internal-bridge');
// audit — журнал событий и сигналы устройства; до routes, чтобы ловить все запросы
require('./audit');
require('./routes');
require('./sockets');

const { main } = require('./core');

main().catch(e => { console.error('❌ Ошибка запуска:', e); process.exit(1); });