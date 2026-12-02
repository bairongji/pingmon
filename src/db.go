package main

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const schema = `
CREATE TABLE IF NOT EXISTS folders(
  id BIGSERIAL PRIMARY KEY,
  parent_id BIGINT REFERENCES folders(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  sort INT NOT NULL DEFAULT 0,
  paused BOOLEAN NOT NULL DEFAULT false,
  maint_until TIMESTAMPTZ,
  settings JSONB NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS tests(
  id BIGSERIAL PRIMARY KEY,
  folder_id BIGINT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  target TEXT NOT NULL,
  opts JSONB NOT NULL DEFAULT '{}',
  settings JSONB NOT NULL DEFAULT '{}',
  paused BOOLEAN NOT NULL DEFAULT false,
  maint_until TIMESTAMPTZ,
  status TEXT NOT NULL DEFAULT 'unknown',
  status_since TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_msg TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS tests_folder ON tests(folder_id);
ALTER TABLE tests ADD COLUMN IF NOT EXISTS asset_tag TEXT NOT NULL DEFAULT '';
ALTER TABLE tests ADD COLUMN IF NOT EXISTS project TEXT NOT NULL DEFAULT '';
ALTER TABLE tests ADD COLUMN IF NOT EXISTS brand TEXT NOT NULL DEFAULT '';
UPDATE tests SET status='up' WHERE status IN ('slow','unknown');
UPDATE tests SET status='paused' WHERE status='maint';
CREATE TABLE IF NOT EXISTS status_log(
  id BIGSERIAL PRIMARY KEY,
  ts TIMESTAMPTZ NOT NULL,
  test_id BIGINT NOT NULL,
  test_name TEXT NOT NULL DEFAULT '',
  target TEXT NOT NULL DEFAULT '',
  folder_id BIGINT,
  old_status TEXT NOT NULL,
  new_status TEXT NOT NULL,
  reply_ms INT NOT NULL DEFAULT -1,
  msg TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS status_log_ts ON status_log(ts DESC);
CREATE INDEX IF NOT EXISTS status_log_test ON status_log(test_id, ts);
CREATE TABLE IF NOT EXISTS stats_5m(
  test_id BIGINT NOT NULL,
  bucket TIMESTAMPTZ NOT NULL,
  ok INT NOT NULL,
  total INT NOT NULL,
  sum_ms BIGINT NOT NULL,
  max_ms INT NOT NULL,
  PRIMARY KEY(test_id, bucket)
);
CREATE INDEX IF NOT EXISTS stats_5m_bucket ON stats_5m(bucket);
CREATE TABLE IF NOT EXISTS stats_1h(
  test_id BIGINT NOT NULL,
  bucket TIMESTAMPTZ NOT NULL,
  ok INT NOT NULL,
  total INT NOT NULL,
  sum_ms BIGINT NOT NULL,
  max_ms INT NOT NULL,
  PRIMARY KEY(test_id, bucket)
);
CREATE INDEX IF NOT EXISTS stats_1h_bucket ON stats_1h(bucket);
CREATE TABLE IF NOT EXISTS alerts(
  id BIGSERIAL PRIMARY KEY,
  ts TIMESTAMPTZ NOT NULL DEFAULT now(),
  folder_id BIGINT,
  folder_path TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  count INT NOT NULL DEFAULT 1,
  delivery TEXT NOT NULL DEFAULT '',
  err TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS alerts_ts ON alerts(ts DESC);
CREATE TABLE IF NOT EXISTS kv(k TEXT PRIMARY KEY, v JSONB NOT NULL);
CREATE TABLE IF NOT EXISTS users(id SERIAL PRIMARY KEY, username TEXT UNIQUE NOT NULL, pw_hash TEXT NOT NULL);
ALTER TABLE users ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT 'admin';
ALTER TABLE users ADD COLUMN IF NOT EXISTS note TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN IF NOT EXISTS created TIMESTAMPTZ NOT NULL DEFAULT now();
CREATE TABLE IF NOT EXISTS sessions(token TEXT PRIMARY KEY, user_id INT NOT NULL, expires TIMESTAMPTZ NOT NULL);
`

func connectDB(ctx context.Context, dsn string) *pgxpool.Pool {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		log.Fatalf("bad DATABASE_URL: %v", err)
	}
	cfg.MaxConns = 16
	for i := 0; ; i++ {
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err == nil {
			if err = pool.Ping(ctx); err == nil {
				return pool
			}
			pool.Close()
		}
		if i > 60 {
			log.Fatalf("cannot connect database: %v", err)
		}
		log.Printf("waiting for database: %v", err)
		time.Sleep(2 * time.Second)
	}
}

func migrate(ctx context.Context, db *pgxpool.Pool) {
	if _, err := db.Exec(ctx, schema); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	var n int
	db.QueryRow(ctx, `SELECT count(*) FROM folders WHERE parent_id IS NULL`).Scan(&n)
	if n == 0 {
		d := defaultEff()
		s := Settings{Interval: &d.Interval, Retry: &d.Retry, FailCount: &d.FailCount, Timeout: &d.Timeout,
			SlowMs: &d.SlowMs, AlertDown: &d.AlertDown, AlertUp: &d.AlertUp, Webhook: &d.Webhook,
			Browser: &d.Browser, MassThreshold: &d.MassThreshold}
		if _, err := db.Exec(ctx, `INSERT INTO folders(name, settings) VALUES('全部', $1)`, s); err != nil {
			log.Fatalf("create root: %v", err)
		}
	}
}
