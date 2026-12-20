#!/usr/bin/env node
// Скрипт для скачивания Stockfish.js в папку public/js
// Запусти один раз: node download-stockfish.js

const https = require('https');
const fs = require('fs');
const path = require('path');
const crypto = require('crypto');

const URL = 'https://cdn.jsdelivr.net/npm/stockfish.js@10.0.2/stockfish.js';
const OUT = path.join(__dirname, 'public', 'js', 'stockfish.js');
// Ожидаемый SHA-256 сборки. Пустая строка = контрольная сумма не сверяется
// (заполняется после первой ручной проверки скачанного файла).
const EXPECTED_SHA256 = '';

if (fs.existsSync(OUT)) {
  console.log('✅ stockfish.js уже существует:', OUT);
  process.exit(0);
}

function download(url, redirectsLeft = 5) {
  return new Promise((resolve, reject) => {
    https.get(url, (res) => {
      // Редиректы обрабатываем сами: иначе тело 3xx сохранилось бы как файл.
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
        res.resume();
        if (redirectsLeft <= 0) return reject(new Error('слишком много редиректов'));
        const next = new URL(res.headers.location, url).toString();
        return resolve(download(next, redirectsLeft - 1));
      }
      if (res.statusCode !== 200) {
        res.resume();
        return reject(new Error(`HTTP ${res.statusCode} — не удалось скачать ${url}`));
      }
      const ct = res.headers['content-type'] || '';
      if (!/javascript|octet-stream|text\/plain/i.test(ct)) {
        res.resume();
        return reject(new Error(`неожиданный Content-Type: ${ct}`));
      }
      resolve(res);
    }).on('error', reject);
  });
}

async function main() {
  console.log('📥 Скачиваю Stockfish.js...');
  const res = await download(URL);
  const tmp = OUT + '.tmp';
  await new Promise((resolve, reject) => {
    const file = fs.createWriteStream(tmp);
    res.pipe(file);
    file.on('finish', () => file.close(resolve));
    file.on('error', reject);
  });
  const hash = crypto.createHash('sha256').update(fs.readFileSync(tmp)).digest('hex');
  if (EXPECTED_SHA256 && hash !== EXPECTED_SHA256) {
    fs.unlinkSync(tmp);
    throw new Error(`SHA-256 не совпал: ${hash}`);
  }
  // Атомарное переименование после полной проверки: наполовину скачанный
  // или битый файл никогда не остаётся под итоговым именем.
  fs.renameSync(tmp, OUT);
  console.log('✅ Stockfish.js скачан в', OUT, `(sha256 ${hash.slice(0, 16)}…)`);
  console.log('🚀 Теперь запусти: npm start');
}

main().catch((err) => {
  try { fs.unlinkSync(OUT + '.tmp'); } catch {}
  console.error('❌ Ошибка скачивания:', err.message);
  console.log('Попробуй вручную скачать:\n' + URL + '\nи сохрани как public/js/stockfish.js');
  process.exit(1);
});
