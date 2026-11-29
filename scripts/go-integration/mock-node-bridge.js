// mock-node-bridge.js — заглушка Node.js-части для интеграционных тестов Go.
// Реализует только /internal/* (presence, automod, sync) на чистом http
// (без npm-зависимостей). Записывает все вызовы моста в список
// GET /mock/log — интеграционный тест проверяет, что Go действительно
// шлёт automod-события и зеркалирует записи.
'use strict';

const http = require('http');

const SECRET = process.env.INTERNAL_BRIDGE_SECRET || 'bridge_test_secret_0123456789abcdef';
let ONLINE = process.env.MOCK_ONLINE_USERS ? process.env.MOCK_ONLINE_USERS.split(',') : [];

const calls = [];

function guard(req, res) {
  const key = req.headers['x-internal-key'];
  if (key !== SECRET) {
    res.writeHead(403, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ error: 'Запрещено' }));
    return false;
  }
  return true;
}

function readBody(req) {
  return new Promise((resolve) => {
    let data = '';
    req.on('data', (c) => (data += c));
    req.on('end', () => resolve(data));
  });
}

const server = http.createServer(async (req, res) => {
  const url = req.url.split('?')[0];

  // Тестовый хелперы (не часть моста)
  if (url === '/mock/log' && req.method === 'GET') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ calls }));
    return;
  }
  if (url === '/mock/reset' && req.method === 'POST') {
    calls.length = 0;
    res.writeHead(200);
    res.end('ok');
    return;
  }
  if (url === '/mock/online' && req.method === 'POST') {
    const body = JSON.parse((await readBody(req)) || '{}');
    ONLINE = Array.isArray(body.users) ? body.users : [];
    res.writeHead(200);
    res.end('ok');
    return;
  }

  if (!guard(req, res)) return;

  if (url === '/internal/presence' && req.method === 'GET') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ users: ONLINE }));
    return;
  }

  if (url === '/internal/automod/record' && req.method === 'POST') {
    const body = JSON.parse((await readBody(req)) || '{}');
    calls.push({ kind: 'automod', ...body });
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ ok: true }));
    return;
  }

  if (url.startsWith('/internal/sync/') && req.method === 'POST') {
    const body = JSON.parse((await readBody(req)) || '{}');
    calls.push({ kind: 'sync', endpoint: url, ...body });
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ ok: true }));
    return;
  }

  res.writeHead(404, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify({ error: 'Не найдено' }));
});

const port = Number(process.env.MOCK_BRIDGE_PORT || 10010);
server.listen(port, '127.0.0.1', () => {
  console.log(`mock-node-bridge listening 127.0.0.1:${port}`);
});
