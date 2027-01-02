package server

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"

	"github.com/goosecrew/zontik/internal/protocol"
)

const schema = `
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (token_hash TEXT PRIMARY KEY, expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS enroll_codes (code_hash TEXT PRIMARY KEY, name TEXT NOT NULL, expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS devices (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	hostname TEXT NOT NULL,
	version TEXT NOT NULL DEFAULT '',
	blocked TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_seen INTEGER NOT NULL DEFAULT 0,
	last_event INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS commands (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	type TEXT NOT NULL,
	text TEXT NOT NULL,
	sid TEXT NOT NULL DEFAULT '',
	minutes INTEGER NOT NULL DEFAULT 0,
	app TEXT NOT NULL DEFAULT '',
	time_grant TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS commands_device ON commands(device_id, finished_at);
CREATE TABLE IF NOT EXISTS users (
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	sid TEXT NOT NULL,
	name TEXT NOT NULL,
	present INTEGER NOT NULL DEFAULT 0,
	managed INTEGER NOT NULL DEFAULT 0,
	limit_minutes INTEGER NOT NULL DEFAULT 0,
	from_minute INTEGER NOT NULL DEFAULT 0,
	to_minute INTEGER NOT NULL DEFAULT 0,
	reset_hour INTEGER NOT NULL,
	state TEXT NOT NULL DEFAULT '',
	active INTEGER NOT NULL DEFAULT 0,
	extra INTEGER NOT NULL DEFAULT 0,
	remaining INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (device_id, sid)
);
CREATE TABLE IF NOT EXISTS app_rules (
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	sid TEXT NOT NULL,
	app_key TEXT NOT NULL,
	path TEXT NOT NULL,
	name TEXT NOT NULL,
	limit_minutes INTEGER NOT NULL DEFAULT 0,
	from_minute INTEGER NOT NULL DEFAULT 0,
	to_minute INTEGER NOT NULL DEFAULT 0,
	banned INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (device_id, sid, app_key)
);
CREATE TABLE IF NOT EXISTS app_reports (
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	sid TEXT NOT NULL,
	report TEXT NOT NULL,
	PRIMARY KEY (device_id, sid)
);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at INTEGER NOT NULL,
	source TEXT NOT NULL,
	device TEXT NOT NULL,
	text TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_time ON events(created_at);
CREATE TABLE IF NOT EXISTS days (
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	sid TEXT NOT NULL,
	day TEXT NOT NULL,
	active INTEGER NOT NULL,
	extra INTEGER NOT NULL,
	idle INTEGER NOT NULL,
	PRIMARY KEY (device_id, sid, day)
);
CREATE TABLE IF NOT EXISTS app_days (
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	sid TEXT NOT NULL,
	day TEXT NOT NULL,
	app_key TEXT NOT NULL,
	path TEXT NOT NULL,
	name TEXT NOT NULL,
	seconds INTEGER NOT NULL,
	PRIMARY KEY (device_id, sid, day, app_key)
);
CREATE TABLE IF NOT EXISTS power_days (
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	day TEXT NOT NULL,
	seconds INTEGER NOT NULL,
	PRIMARY KEY (device_id, day)
);
CREATE TABLE IF NOT EXISTS vouchers (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	sid TEXT NOT NULL,
	code TEXT NOT NULL,
	salt TEXT NOT NULL,
	hash TEXT NOT NULL,
	minutes INTEGER NOT NULL,
	app TEXT NOT NULL DEFAULT '',
	app_name TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	delivered_at INTEGER NOT NULL DEFAULT 0,
	used_at INTEGER NOT NULL DEFAULT 0,
	cancelled_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS vouchers_device ON vouchers(device_id, used_at);`

const (
	sessionIdle   = 15 * time.Minute
	enrollTTL     = time.Hour
	commandTTL    = time.Hour
	minPassword   = 6
	codeAlphabet  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32 символа без похожих 0/O и 1/I
	enrollCodeLen = 8
)

var errNotFound = errors.New("не найдено")

type Store struct {
	db  *sql.DB
	now func() time.Time
}

type Device struct {
	ID, Name, Hostname, Version, Blocked string
	CreatedAt, LastSeen                  int64
	// PowerSince: когда компьютер включили. PowerToday: сколько секунд он проработал
	// за день PowerDay, последний, о котором сообщил агент.
	PowerSince, PowerToday int64
	PowerDay               string
}

type Command struct {
	ID                    int64
	Type                  string
	Text, Error           string
	CreatedAt, FinishedAt int64
}

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// Колонки, которых не было в прежних версиях базы.
	for _, c := range [][3]string{
		{"commands", "app", "TEXT NOT NULL DEFAULT ''"}, {"commands", "time_grant", "TEXT NOT NULL DEFAULT ''"},
		{"users", "locked", "INTEGER NOT NULL DEFAULT 0"}, {"users", "last_active", "INTEGER NOT NULL DEFAULT 0"},
		{"devices", "power_since", "INTEGER NOT NULL DEFAULT 0"}, {"devices", "power_today", "INTEGER NOT NULL DEFAULT 0"}, {"devices", "power_day", "TEXT NOT NULL DEFAULT ''"},
	} {
		var have int
		err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, c[0], c[1]).Scan(&have)
		if err == nil && have == 0 {
			_, err = db.Exec(`ALTER TABLE ` + c[0] + ` ADD COLUMN ` + c[1] + ` ` + c[2])
		}
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db, time.Now}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// --- пароль и сессии

func (s *Store) SetPassword(password string) error {
	if len([]rune(password)) < minPassword {
		return errors.New("пароль должен быть не короче 6 символов")
	}
	if err := s.saveSecret("password", password); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM sessions`)
	return err
}

// saveSecret хранит хеш, по которому пароль или код проверяют, и рядом сам секрет,
// зашифрованный ключом этого компьютера: родитель может посмотреть его в панели.
func (s *Store) saveSecret(key, secret string) error {
	h, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if _, err = s.db.Exec(`INSERT INTO settings VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(h)); err != nil {
		return err
	}
	return s.saveView(key, secret)
}

func (s *Store) saveView(key, secret string) error {
	sealed, err := seal(secret)
	if err != nil {
		// Показать будет нечего, но старое значение оставлять нельзя: оно уже неверно.
		_, err = s.db.Exec(`DELETE FROM settings WHERE key = ?`, key+"_view")
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key+"_view", sealed)
	return err
}

// Secret возвращает сам пароль ("password") или родительский код ("child_code"),
// если сервер может его показать.
func (s *Store) Secret(key string) (string, bool) {
	var sealed string
	if s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key+"_view").Scan(&sealed) != nil {
		return "", false
	}
	plain, err := unseal(sealed)
	return plain, err == nil
}

// RememberPassword вызывают после удачного входа. Пароль, заданный до того, как
// сервер научился его показывать, или перенесённый с другого компьютера,
// запоминается здесь.
func (s *Store) RememberPassword(password string) {
	if have, ok := s.Secret("password"); !ok || have != password {
		s.saveView("password", password)
	}
}

// SetChildCode меняет родительский код, который вводят на компьютере ребёнка.
// Он отделён от пароля панели: ребёнок может подсмотреть, как его набирают.
func (s *Store) SetChildCode(code string) error { return s.saveSecret("child_code", code) }

// ChildCodeHash возвращает пустую строку, если код не задан.
func (s *Store) ChildCodeHash() (h string, err error) {
	err = s.db.QueryRow(`SELECT value FROM settings WHERE key = 'child_code'`).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return h, err
}

func (s *Store) HasPassword() bool {
	var n int
	return s.db.QueryRow(`SELECT count(*) FROM settings WHERE key = 'password'`).Scan(&n) == nil && n > 0
}

func (s *Store) CheckPassword(password string) bool {
	var h string
	if s.db.QueryRow(`SELECT value FROM settings WHERE key = 'password'`).Scan(&h) != nil {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(h), []byte(password)) == nil
}

func (s *Store) NewSession() (string, error) {
	token := randomToken()
	now := s.now()
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, now.Unix()); err != nil {
		return "", err
	}
	_, err := s.db.Exec(`INSERT INTO sessions VALUES (?, ?)`, hash(token), now.Add(sessionIdle).Unix())
	return token, err
}

// UseSession проверяет сессию. Фоновое обновление страницы (extend=false) её
// не продлевает, иначе открытая вкладка никогда бы не вышла по бездействию.
func (s *Store) UseSession(token string, extend bool) bool {
	now := s.now()
	var expires int64
	if s.db.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash = ?`, hash(token)).Scan(&expires) != nil || expires < now.Unix() {
		return false
	}
	if extend {
		s.db.Exec(`UPDATE sessions SET expires_at = ? WHERE token_hash = ?`, now.Add(sessionIdle).Unix(), hash(token))
	}
	return true
}

func (s *Store) EndSession(token string) {
	s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hash(token))
}

// --- устройства

func (s *Store) NewEnrollCode(name string) (string, error) {
	b := make([]byte, enrollCodeLen)
	rand.Read(b)
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
	}
	now := s.now()
	if _, err := s.db.Exec(`DELETE FROM enroll_codes WHERE expires_at < ?`, now.Unix()); err != nil {
		return "", err
	}
	_, err := s.db.Exec(`INSERT INTO enroll_codes VALUES (?, ?, ?)`, hash(string(b)), name, now.Add(enrollTTL).Unix())
	return string(b[:4]) + "-" + string(b[4:]), err
}

// Enroll обменивает одноразовый код на постоянный токен устройства.
func (s *Store) Enroll(code, hostname string) (id, token string, err error) {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	now := s.now().Unix()
	var name string
	err = tx.QueryRow(`DELETE FROM enroll_codes WHERE code_hash = ? AND expires_at >= ? RETURNING name`, hash(code), now).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", errNotFound
	}
	if err != nil {
		return "", "", err
	}
	id, token = randomToken()[:16], randomToken()
	if _, err := tx.Exec(`INSERT INTO devices (id, name, token_hash, hostname, created_at) VALUES (?, ?, ?, ?, ?)`, id, name, hash(token), hostname, now); err != nil {
		return "", "", err
	}
	return id, token, tx.Commit()
}

const deviceColumns = `id, name, hostname, version, blocked, created_at, last_seen, power_since, power_today, power_day`

func scanDevice(row interface{ Scan(...any) error }) (d Device, err error) {
	err = row.Scan(&d.ID, &d.Name, &d.Hostname, &d.Version, &d.Blocked, &d.CreatedAt, &d.LastSeen, &d.PowerSince, &d.PowerToday, &d.PowerDay)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return d, err
}

func (s *Store) DeviceByToken(token string) (Device, error) {
	return scanDevice(s.db.QueryRow(`SELECT `+deviceColumns+` FROM devices WHERE token_hash = ?`, hash(token)))
}

func (s *Store) Device(id string) (Device, error) {
	return scanDevice(s.db.QueryRow(`SELECT `+deviceColumns+` FROM devices WHERE id = ?`, id))
}

func (s *Store) Devices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT ` + deviceColumns + ` FROM devices ORDER BY name, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) DeleteDevice(id string) error {
	_, err := s.db.Exec(`DELETE FROM devices WHERE id = ?`, id)
	return err
}

func (s *Store) Seen(id, hostname, version string, blocked []string) error {
	_, err := s.db.Exec(`UPDATE devices SET hostname = ?, version = ?, blocked = ?, last_seen = ? WHERE id = ?`,
		hostname, version, strings.Join(blocked, ", "), s.now().Unix(), id)
	return err
}

// --- команды

func (s *Store) AddCommand(deviceID string, c protocol.Command) error {
	grant := ""
	if c.Grant != nil {
		b, err := json.Marshal(c.Grant)
		if err != nil {
			return err
		}
		grant = string(b)
	}
	_, err := s.db.Exec(`INSERT INTO commands (device_id, type, text, sid, minutes, app, time_grant, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		deviceID, c.Type, c.Text, c.SID, c.Minutes, c.App, grant, s.now().Unix())
	return err
}

func (s *Store) FinishCommand(deviceID string, r protocol.CommandResult) error {
	_, err := s.db.Exec(`UPDATE commands SET finished_at = ?, error = ? WHERE id = ? AND device_id = ? AND finished_at = 0`,
		s.now().Unix(), r.Error, r.ID, deviceID)
	return err
}

// keeps: команда ждёт компьютер сколько угодно. Закрытый родителем компьютер должен
// оказаться закрытым, даже если его включат через неделю.
func keeps(kind string) bool { return kind == protocol.CommandLock || kind == protocol.CommandUnlock }

// PendingLocks: что ещё не выполнено, по SID. true означает «закрыть».
func (s *Store) PendingLocks(deviceID string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT sid, type FROM commands WHERE device_id = ? AND finished_at = 0 AND type IN ('lock', 'unlock') ORDER BY id`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var sid, kind string
		if err := rows.Scan(&sid, &kind); err != nil {
			return nil, err
		}
		out[sid] = kind == protocol.CommandLock
	}
	return out, rows.Err()
}

// PendingCommands не отдаёт устаревшие команды: вчерашнее сообщение только запутает.
// Блокировки это не касается, см. keeps.
func (s *Store) PendingCommands(deviceID string) ([]protocol.Command, error) {
	rows, err := s.db.Query(`SELECT id, type, text, sid, minutes, app, time_grant FROM commands WHERE device_id = ? AND finished_at = 0 AND (created_at > ? OR type IN ('lock', 'unlock')) ORDER BY id LIMIT 20`,
		deviceID, s.now().Add(-commandTTL).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.Command
	for rows.Next() {
		var c protocol.Command
		var grant string
		if err := rows.Scan(&c.ID, &c.Type, &c.Text, &c.SID, &c.Minutes, &c.App, &grant); err != nil {
			return nil, err
		}
		if grant != "" {
			if err := json.Unmarshal([]byte(grant), &c.Grant); err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) RecentCommands(deviceID string) ([]Command, error) {
	rows, err := s.db.Query(`SELECT id, type, text, error, created_at, finished_at FROM commands WHERE device_id = ? ORDER BY id DESC LIMIT 20`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Command
	for rows.Next() {
		var c Command
		if err := rows.Scan(&c.ID, &c.Type, &c.Text, &c.Error, &c.CreatedAt, &c.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
