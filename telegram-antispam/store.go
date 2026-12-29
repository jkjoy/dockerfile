package main

import (
	"database/sql"
	"encoding/json"

	_ "modernc.org/sqlite"
)

type settings struct {
	Disabled   bool
	DryRun     bool
	ReportsOff bool
	JoinOff    bool
	BuiltinOff bool
	Action     string
	Threshold  int
	Keywords   []string
	Patterns   []string
	White      []int64
	Black      []int64
}

type event struct {
	At      int64
	User    int64
	Reason  string
	Action  string
	Deleted bool
	Success bool
}

type totals struct {
	Hits    int
	Deleted int
	Banned  int
	Muted   int
}

type store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS join_checks (
	chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL,
	message_id INTEGER NOT NULL, nonce TEXT NOT NULL,
	correct INTEGER NOT NULL, deadline INTEGER NOT NULL,
	PRIMARY KEY(chat_id, user_id)
);
CREATE TABLE IF NOT EXISTS settings (
	chat_id INTEGER PRIMARY KEY,
	config TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	chat_id INTEGER NOT NULL,
	at INTEGER NOT NULL,
	user_id INTEGER NOT NULL,
	reason TEXT NOT NULL,
	action TEXT NOT NULL,
	deleted INTEGER NOT NULL,
	success INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS events_chat_at ON events(chat_id, at DESC, seq DESC);
CREATE TABLE IF NOT EXISTS groups (
	chat_id INTEGER PRIMARY KEY,
	title TEXT NOT NULL,
	kind TEXT NOT NULL,
	visible INTEGER NOT NULL DEFAULT 1
);
`

func openStore(path string) (*store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// A single connection keeps :memory: stores consistent and is sufficient for
	// this small state database.
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &store{db: db}, nil
}

func (s *store) close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *store) save(id int64, cfg settings) error {
	config, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO settings(chat_id, config) VALUES (?, ?)
ON CONFLICT(chat_id) DO UPDATE SET config=excluded.config`, id, string(config))
	return err
}

func (s *store) load(id int64) (settings, error) {
	var cfg settings
	var config string
	err := s.db.QueryRow(`SELECT config FROM settings WHERE chat_id = ?`, id).Scan(&config)
	if err == sql.ErrNoRows {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (s *store) record(id int64, e event) error {
	_, err := s.db.Exec(`
INSERT INTO events(chat_id, at, user_id, reason, action, deleted, success)
VALUES (?, ?, ?, ?, ?, ?, ?)`, id, e.At, e.User, e.Reason, e.Action, e.Deleted, e.Success)
	return err
}

func (s *store) stats(id int64, since int64) (totals, error) {
	var out totals
	err := s.db.QueryRow(`
SELECT
	COALESCE(SUM(CASE WHEN action <> 'unban' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN deleted <> 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN action = 'ban' AND success <> 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN action = 'mute' AND success <> 0 THEN 1 ELSE 0 END), 0)
FROM events WHERE chat_id = ? AND at >= ?`, id, since).Scan(&out.Hits, &out.Deleted, &out.Banned, &out.Muted)
	return out, err
}

func (s *store) recent(id int64) ([]event, error) {
	rows, err := s.db.Query(`
SELECT at, user_id, reason, action, deleted, success
FROM events WHERE chat_id = ? ORDER BY at DESC, seq DESC LIMIT 10`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]event, 0, 10)
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.At, &e.User, &e.Reason, &e.Action, &e.Deleted, &e.Success); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *store) remember(id int64, title string, kind string) error {
	_, err := s.db.Exec(`
INSERT INTO groups(chat_id, title, kind, visible) VALUES (?, ?, ?, 1)
ON CONFLICT(chat_id) DO UPDATE SET title=excluded.title, kind=excluded.kind, visible=1`, id, title, kind)
	return err
}

func (s *store) forget(id int64) error {
	_, err := s.db.Exec(`UPDATE groups SET visible=0 WHERE chat_id = ?`, id)
	return err
}

func (s *store) groups() ([]chat, error) {
	rows, err := s.db.Query(`SELECT chat_id, title, kind FROM groups WHERE visible <> 0 ORDER BY chat_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]chat, 0)
	for rows.Next() {
		var id int64
		var title, kind string
		if err := rows.Scan(&id, &title, &kind); err != nil {
			return nil, err
		}
		out = append(out, chat{ID: id, Title: title, Type: kind})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
