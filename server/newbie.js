'use strict';
// Новые аккаунты: первые 24 часа без общего чата и ЛС (админам писать можно)
const NEWBIE_MS = 24 * 3600 * 1000;

// Текст отказа или null, если писать можно
function newbieBlock(user) {
  if (!user || user.role === 'admin') return null;
  const left = Number(user.createdAt || 0) + NEWBIE_MS - Date.now();
  if (left <= 0) return null;
  return `Чат и ЛС откроются через ${Math.ceil(left / 3600000)} ч: это защита от мультиаккаунтов.`;
}

module.exports = { newbieBlock };