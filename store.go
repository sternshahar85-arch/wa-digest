package main

import (
	"database/sql"
	"time"
)

type msgStore struct{ db *sql.DB }

type storedMsg struct {
	ID, Chat, ChatName, Sender, SenderName, Text, Quoted, Source string
	IsGroup, FromMe                                              bool
	TS                                                           time.Time
}

func openMsgStore(readOnly bool) (*msgStore, error) {
	d := dsn("messages.db")
	if readOnly {
		d += "&mode=ro"
	}
	db, err := sql.Open("sqlite3", d)
	if err != nil {
		return nil, err
	}
	if readOnly {
		return &msgStore{db}, db.Ping()
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS messages (
		id TEXT NOT NULL, chat_jid TEXT NOT NULL, chat_name TEXT, is_group INTEGER,
		sender_jid TEXT, sender_name TEXT, from_me INTEGER, ts INTEGER NOT NULL,
		text TEXT NOT NULL, quoted TEXT, source TEXT,
		PRIMARY KEY (chat_jid, id))`)
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_ts ON messages(ts)`)
	return &msgStore{db}, err
}

func (s *msgStore) save(m storedMsg) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO messages
		(id, chat_jid, chat_name, is_group, sender_jid, sender_name, from_me, ts, text, quoted, source)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.Chat, m.ChatName, b2i(m.IsGroup), m.Sender, m.SenderName, b2i(m.FromMe),
		m.TS.Unix(), m.Text, m.Quoted, m.Source)
	return err
}

// between returns messages with from <= ts < to, oldest first, filtered by config.
func (s *msgStore) between(cfg Config, from, to time.Time) ([]storedMsg, error) {
	rows, err := s.db.Query(`SELECT id, chat_jid, COALESCE(chat_name,''), is_group, COALESCE(sender_jid,''),
		COALESCE(sender_name,''), from_me, ts, text, COALESCE(quoted,''), COALESCE(source,'')
		FROM messages WHERE ts >= ? AND ts < ? ORDER BY ts`, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	return scanMsgs(rows, cfg)
}

func scanMsgs(rows *sql.Rows, cfg Config) ([]storedMsg, error) {
	defer rows.Close()
	var out []storedMsg
	for rows.Next() {
		var m storedMsg
		var g, me int
		var ts int64
		if err := rows.Scan(&m.ID, &m.Chat, &m.ChatName, &g, &m.Sender, &m.SenderName, &me, &ts, &m.Text, &m.Quoted, &m.Source); err != nil {
			return nil, err
		}
		m.IsGroup, m.FromMe, m.TS = g == 1, me == 1, time.Unix(ts, 0)
		if cfg.allowed(m.Chat, m.ChatName) {
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

// rekeyChat moves all rows of oldJID to newJID (LID → phone-number merge).
func (s *msgStore) rekeyChat(oldJID, newJID, name string) error {
	_, err := s.db.Exec(`UPDATE OR IGNORE messages SET chat_jid = ?, chat_name = COALESCE(NULLIF(?, ''), chat_name) WHERE chat_jid = ?`, newJID, name, oldJID)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM messages WHERE chat_jid = ?`, oldJID) // duplicates left behind by OR IGNORE
	return err
}

func (s *msgStore) lidChats() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT chat_jid FROM messages WHERE chat_jid LIKE '%@lid'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var j string
		_ = rows.Scan(&j)
		out = append(out, j)
	}
	return out, nil
}

// groupActivity: message count and last time per group JID (for the settings page).
func (s *msgStore) groupActivity() (map[string][2]int64, error) {
	rows, err := s.db.Query(`SELECT chat_jid, COUNT(*), MAX(ts) FROM messages WHERE chat_jid LIKE '%@g.us' GROUP BY chat_jid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]int64{}
	for rows.Next() {
		var j string
		var n, ts int64
		_ = rows.Scan(&j, &n, &ts)
		out[j] = [2]int64{n, ts}
	}
	return out, nil
}

// dropUnselected deletes stored messages the current selection no longer reads.
func (s *msgStore) dropUnselected(cfg Config) (int64, error) {
	rows, err := s.db.Query(`SELECT DISTINCT chat_jid, COALESCE(chat_name,'') FROM messages`)
	if err != nil {
		return 0, err
	}
	var drop []string
	for rows.Next() {
		var j, n string
		_ = rows.Scan(&j, &n)
		if !cfg.allowed(j, n) {
			drop = append(drop, j)
		}
	}
	rows.Close()
	var total int64
	for _, j := range drop {
		res, err := s.db.Exec(`DELETE FROM messages WHERE chat_jid = ?`, j)
		if err == nil {
			n, _ := res.RowsAffected()
			total += n
		}
	}
	return total, nil
}

func (s *msgStore) prune(days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	res, err := s.db.Exec(`DELETE FROM messages WHERE ts < ?`, time.Now().AddDate(0, 0, -days).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
