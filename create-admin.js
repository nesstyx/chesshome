#!/usr/bin/env node
// create-admin.js — управление аккаунтами через PostgreSQL (DATABASE_URL).
// Проект давно не использует server/data.json: старая версия скрипта
// редактировала его и отчитывалась «готово», не меняя реальную базу.

'use strict';

require('dotenv').config();
const bcrypt = require('bcryptjs');
const { v4: uuidv4 } = require('uuid');
const readline = require('readline');

const DATABASE_URL = process.env.DATABASE_URL;
if (!DATABASE_URL) {
  console.error('❌ DATABASE_URL не задан (проверь .env или переменные окружения)');
  process.exit(1);
}

const { Pool } = require('pg');
const pool = new Pool({ connectionString: DATABASE_URL });

const rl = readline.createInterface({ input: process.stdin, output: process.stdout });
const ask = (q) => new Promise(r => rl.question(q, r));

async function findUser(low) {
  const r = await pool.query('SELECT * FROM users WHERE username_low = $1', [low]);
  return r.rows[0] || null;
}

async function main() {
  console.log('\n♟️  Chess Home — Управление аккаунтами (PostgreSQL)\n');
  console.log('База:', new URL(DATABASE_URL).host + new URL(DATABASE_URL).pathname, '\n');
  const total = (await pool.query('SELECT COUNT(*) AS n FROM users')).rows[0].n;
  console.log(`Пользователей в базе: ${total}`);
  console.log('\n1. Создать/обновить chesshome (admin)\n2. Назначить admin\n3. Список пользователей\n4. Сменить пароль\n5. Выход\n');
  const c = await ask('Выбери (1-5): ');

  if (c === '1') {
    const pw = await ask('Пароль для chesshome: ');
    if (pw.length < 6) { console.log('❌ Минимум 6 символов'); return; }
    const hash = await bcrypt.hash(pw, 10);
    const client = await pool.connect();
    try {
      await client.query('BEGIN');
      const ex = await findUser('chesshome');
      if (ex) {
        await client.query(
          'UPDATE users SET password_hash=$1, role=$2, banned=false WHERE username_low=$3',
          [hash, 'admin', 'chesshome']);
        console.log('✅ chesshome обновлён (admin, бан снят)');
      } else {
        await client.query(
          `INSERT INTO users (id, username, username_low, email, password_hash, rating,
             games_played, wins, losses, draws, avatar, role, banned, created_at)
           VALUES ($1,'chesshome','chesshome',NULL,$2,1200,0,0,0,0,NULL,'admin',false,$3)`,
          [uuidv4(), hash, Date.now()]);
        console.log('✅ chesshome создан (admin)');
      }
      await client.query('COMMIT');
    } catch (e) {
      await client.query('ROLLBACK');
      throw e;
    } finally {
      client.release();
    }
  } else if (c === '2') {
    const u = await ask('Ник: ');
    const user = await findUser(u.toLowerCase());
    if (!user) { console.log('❌ Не найден'); return; }
    await pool.query('UPDATE users SET role = $1 WHERE username_low = $2', ['admin', u.toLowerCase()]);
    console.log(`✅ ${user.username} теперь admin`);
  } else if (c === '3') {
    const r = await pool.query('SELECT username, role, banned, rating, games_played FROM users ORDER BY created_at ASC LIMIT 200');
    console.log('\n── Пользователи ──');
    for (const u of r.rows)
      console.log(`  ${u.username}${u.role === 'admin' ? ' [ADMIN]' : ''}${u.banned ? ' [БАН]' : ''} — ★${u.rating} · ${u.games_played} партий`);
    console.log('──────────────────\n');
  } else if (c === '4') {
    const u = await ask('Ник: ');
    const user = await findUser(u.toLowerCase());
    if (!user) { console.log('❌ Не найден'); return; }
    const pw = await ask('Новый пароль: ');
    if (pw.length < 6) { console.log('❌ Минимум 6 символов'); return; }
    const hash = await bcrypt.hash(pw, 10);
    await pool.query('UPDATE users SET password_hash = $1 WHERE username_low = $2', [hash, u.toLowerCase()]);
    console.log(`✅ Пароль ${user.username} изменён`);
  }
}

main()
  .catch(e => { console.error('❌', e.message); process.exitCode = 1; })
  .finally(() => { rl.close(); pool.end(); });
