// scripts/dev-init-schema.js — создание основной схемы БД для локального стенда.
// В проде схему накатывали вручную/миграциями; здесь минимальный набор таблиц,
// на котором поднимается сервер (server/core.js создаёт остальные CREATE TABLE
// IF NOT EXISTS при старте — см. main() в core.js и роуты).
'use strict';
require('dotenv').config();
const { Pool } = require('pg');

const DDL = [
  `CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    username_low TEXT NOT NULL UNIQUE,
    email TEXT,
    password_hash TEXT NOT NULL,
    rating INTEGER NOT NULL DEFAULT 1200,
    games_played INTEGER NOT NULL DEFAULT 0,
    wins INTEGER NOT NULL DEFAULT 0,
    losses INTEGER NOT NULL DEFAULT 0,
    draws INTEGER NOT NULL DEFAULT 0,
    avatar TEXT,
    role TEXT NOT NULL DEFAULT 'user',
    banned BOOLEAN NOT NULL DEFAULT FALSE,
    ban_reason TEXT,
    created_at BIGINT NOT NULL,
    created_from_ip TEXT,
    created_device_id TEXT,
    puzzle_rating INTEGER,
    puzzle_solved INTEGER,
    puzzle_attempted INTEGER,
    storm_best INTEGER NOT NULL DEFAULT 0,
    storm_runs INTEGER NOT NULL DEFAULT 0,
    emoji TEXT NOT NULL DEFAULT '',
    bio TEXT NOT NULL DEFAULT '',
    fshr_rating INTEGER,
    fide_rating INTEGER,
    vip_until BIGINT,
    badges JSONB NOT NULL DEFAULT '[]',
    shadow_banned BOOLEAN NOT NULL DEFAULT FALSE,
    shadow_ban_reason TEXT
  )`,
  `CREATE TABLE IF NOT EXISTS games (
    id TEXT PRIMARY KEY,
    white TEXT NOT NULL,
    black TEXT NOT NULL,
    result TEXT,
    reason TEXT,
    moves JSONB,
    time_control TEXT,
    ended_at BIGINT,
    berserk JSONB,
    accuracy JSONB,
    tournament_id TEXT,
    rated BOOLEAN NOT NULL DEFAULT TRUE,
    white_rating_before INTEGER,
    black_rating_before INTEGER,
    white_rating_after INTEGER,
    black_rating_after INTEGER
  )`,
  `CREATE TABLE IF NOT EXISTS tournaments (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT,
    time_control TEXT NOT NULL,
    duration_minutes INTEGER NOT NULL,
    starts_at BIGINT NOT NULL,
    ends_at BIGINT NOT NULL,
    max_participants INTEGER,
    min_rating INTEGER,
    max_rating INTEGER,
    blacklist JSONB NOT NULL DEFAULT '[]',
    created_by TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    participants JSONB NOT NULL DEFAULT '[]',
    games JSONB NOT NULL DEFAULT '[]',
    winner TEXT,
    club_id TEXT,
    club_only BOOLEAN NOT NULL DEFAULT FALSE,
    is_interclub BOOLEAN NOT NULL DEFAULT FALSE,
    team_ids JSONB NOT NULL DEFAULT '[]'
  )`,
  `CREATE TABLE IF NOT EXISTS clubs (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT,
    created_at BIGINT NOT NULL,
    created_by TEXT NOT NULL,
    admins JSONB NOT NULL DEFAULT '[]',
    members JSONB NOT NULL DEFAULT '[]',
    member_count INTEGER NOT NULL DEFAULT 0,
    official BOOLEAN NOT NULL DEFAULT FALSE,
    slug TEXT
  )`,
  `CREATE TABLE IF NOT EXISTS chat_messages (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    message TEXT NOT NULL,
    role TEXT,
    timestamp BIGINT NOT NULL,
    shadow_hidden BOOLEAN NOT NULL DEFAULT FALSE,
    emoji TEXT NOT NULL DEFAULT '',
    vip BOOLEAN NOT NULL DEFAULT FALSE
  )`,
  `CREATE INDEX IF NOT EXISTS idx_chat_messages_ts ON chat_messages (timestamp DESC)`,
  `CREATE TABLE IF NOT EXISTS ip_bans (ip TEXT PRIMARY KEY, reason TEXT, until BIGINT)`,
  `CREATE TABLE IF NOT EXISTS device_bans (device_id TEXT PRIMARY KEY, reason TEXT)`,
  `CREATE TABLE IF NOT EXISTS deleted_usernames (username_low TEXT PRIMARY KEY, deleted_at BIGINT NOT NULL)`,
  `CREATE TABLE IF NOT EXISTS dm_messages (
    id TEXT PRIMARY KEY,
    sender TEXT NOT NULL,
    recipient TEXT NOT NULL,
    text TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    read BOOLEAN NOT NULL DEFAULT FALSE,
    reply_to TEXT
  )`,
  `CREATE TABLE IF NOT EXISTS follows (
    follower TEXT NOT NULL,
    following TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (follower, following)
  )`,
  `CREATE TABLE IF NOT EXISTS puzzles (
    id TEXT PRIMARY KEY,
    fen TEXT NOT NULL,
    solution TEXT NOT NULL,
    topic TEXT,
    difficulty TEXT,
    created_at BIGINT NOT NULL DEFAULT 0
  )`,
  `CREATE TABLE IF NOT EXISTS puzzle_attempts (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    puzzle_id TEXT NOT NULL,
    correct BOOLEAN NOT NULL,
    created_at BIGINT NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS puzzle_storm_runs (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    score INTEGER NOT NULL,
    created_at BIGINT NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS blog_posts (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    author TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'draft',
    views INTEGER NOT NULL DEFAULT 0,
    likes INTEGER NOT NULL DEFAULT 0,
    liked_by JSONB NOT NULL DEFAULT '[]',
    created_at BIGINT NOT NULL,
    updated_at BIGINT,
    community BOOLEAN NOT NULL DEFAULT FALSE
  )`,
  `CREATE TABLE IF NOT EXISTS blog_comments (
    id TEXT PRIMARY KEY,
    post_id TEXT NOT NULL,
    author TEXT NOT NULL,
    body TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    deleted BOOLEAN NOT NULL DEFAULT FALSE,
    deleted_by TEXT,
    edit_count INTEGER NOT NULL DEFAULT 0,
    edited_at BIGINT
  )`,
  `CREATE TABLE IF NOT EXISTS blog_comment_reactions (
    comment_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    emoji TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (comment_id, user_id)
  )`,
  `CREATE TABLE IF NOT EXISTS news_posts (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    author TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'draft',
    views INTEGER NOT NULL DEFAULT 0,
    likes INTEGER NOT NULL DEFAULT 0,
    dislikes INTEGER NOT NULL DEFAULT 0,
    cover TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL,
    updated_at BIGINT
  )`,
  `CREATE TABLE IF NOT EXISTS news_comments (
    id TEXT PRIMARY KEY,
    post_id TEXT NOT NULL,
    author TEXT NOT NULL,
    body TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    deleted BOOLEAN NOT NULL DEFAULT FALSE
  )`,
  `CREATE TABLE IF NOT EXISTS news_authors (
    username TEXT NOT NULL PRIMARY KEY,
    username_low TEXT NOT NULL UNIQUE,
    created_at BIGINT NOT NULL DEFAULT 0
  )`,
  `CREATE TABLE IF NOT EXISTS forum_threads (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL,
    author TEXT NOT NULL,
    author_id TEXT,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    last_activity_at BIGINT NOT NULL,
    reply_count INTEGER NOT NULL DEFAULT 0,
    views INTEGER NOT NULL DEFAULT 0
  )`,
  `CREATE TABLE IF NOT EXISTS forum_replies (
    id TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL,
    author TEXT NOT NULL,
    body TEXT NOT NULL,
    created_at BIGINT NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS forum_reply_reactions (
    reply_id TEXT NOT NULL,
    username_low TEXT NOT NULL,
    emoji TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (reply_id, username_low)
  )`,
  `CREATE TABLE IF NOT EXISTS reports (
    id TEXT PRIMARY KEY,
    reporter TEXT NOT NULL,
    target_username TEXT NOT NULL,
    reason TEXT NOT NULL,
    details TEXT,
    status TEXT NOT NULL DEFAULT 'new',
    created_at BIGINT NOT NULL,
    reviewed_by TEXT,
    reviewed_at BIGINT
  )`,
  `CREATE TABLE IF NOT EXISTS challenges (
    id TEXT PRIMARY KEY,
    data JSONB NOT NULL,
    created_at BIGINT NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS tournament_chat_messages (
    tournament_id TEXT NOT NULL,
    id TEXT NOT NULL,
    username TEXT NOT NULL,
    role TEXT,
    message TEXT NOT NULL,
    timestamp BIGINT NOT NULL,
    is_system BOOLEAN NOT NULL DEFAULT FALSE,
    is_muted BOOLEAN NOT NULL DEFAULT FALSE,
    shadow_hidden BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (tournament_id, id)
  )`,
  `CREATE TABLE IF NOT EXISTS club_chat_messages (
    club_id TEXT NOT NULL,
    id TEXT NOT NULL,
    username TEXT NOT NULL,
    role TEXT,
    message TEXT NOT NULL,
    timestamp BIGINT NOT NULL,
    PRIMARY KEY (club_id, id)
  )`,
  `CREATE TABLE IF NOT EXISTS blog_likes (
    post_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (post_id, user_id)
  )`,
  `CREATE TABLE IF NOT EXISTS blog_views (
    post_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (post_id, user_id)
  )`,
  `CREATE TABLE IF NOT EXISTS blog_comment_bans (
    post_id TEXT NOT NULL,
    username_low TEXT NOT NULL,
    type TEXT NOT NULL,
    until BIGINT,
    PRIMARY KEY (post_id, username_low)
  )`,
  `CREATE TABLE IF NOT EXISTS puzzle_topics (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    description TEXT,
    sort_order INTEGER NOT NULL DEFAULT 0
  )`,
];

async function main() {
  const pool = new Pool({ connectionString: process.env.DATABASE_URL });
  for (const sql of DDL) {
    await pool.query(sql);
  }
  console.log(`OK: ${DDL.length} DDL statements applied`);
  await pool.end();
}

main().catch(e => { console.error('FAIL:', e.message); process.exit(1); });
