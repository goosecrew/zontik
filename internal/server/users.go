package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

const (
	maxUsers     = 50
	defaultReset = 4
)

var sidPattern = regexp.MustCompile(`^S-1-[0-9-]{1,180}$`)

// User: учётная запись Windows на компьютере ребёнка.
type User struct {
	SID, Name string
	Present   bool
	Managed   bool
	rules.Settings
	State rules.State
	// Locked: компьютер закрыт из панели. LockPending: команда об этом ещё в пути,
	// Locked тогда показывает, чего хочет родитель.
	Locked, LockPending      bool
	Active, Extra, Remaining int64 // секунды

	// Заполняет fillApps. Current: программа на переднем плане, Seen: замеченные
	// программы без ограничений.
	Current string
	Apps    []UserApp
	Seen    []protocol.AppReport
}

const userColumns = `sid, name, present, managed, limit_minutes, from_minute, to_minute, reset_hour, state, active, extra, remaining, locked`

func scanUser(row interface{ Scan(...any) error }) (u User, err error) {
	err = row.Scan(&u.SID, &u.Name, &u.Present, &u.Managed, &u.LimitMinutes, &u.From, &u.To, &u.ResetHour, &u.State, &u.Active, &u.Extra, &u.Remaining, &u.Locked)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return u, err
}

func (s *Store) Users(deviceID string) ([]User, error) {
	rows, err := s.db.Query(`SELECT `+userColumns+` FROM users WHERE device_id = ? ORDER BY managed DESC, name, sid`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) User(deviceID, sid string) (User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE device_id = ? AND sid = ?`, deviceID, sid))
}

// SaveReport обновляет то, что сообщил агент. Настройки родителя он не меняет.
func (s *Store) SaveReport(deviceID string, r protocol.UserReport) error {
	_, err := s.db.Exec(`INSERT INTO users (device_id, sid, name, present, reset_hour, state, active, extra, remaining, locked)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(device_id, sid) DO UPDATE SET name = excluded.name, present = excluded.present, state = excluded.state,
			active = excluded.active, extra = excluded.extra, remaining = excluded.remaining, locked = excluded.locked`,
		deviceID, r.SID, r.Name, r.Present, defaultReset, r.State, r.ActiveSeconds, r.ExtraSeconds, r.RemainingSeconds, r.Locked)
	return err
}

func (s *Store) SaveSettings(deviceID, sid string, managed bool, set rules.Settings) error {
	_, err := s.db.Exec(`UPDATE users SET managed = ?, limit_minutes = ?, from_minute = ?, to_minute = ?, reset_hour = ? WHERE device_id = ? AND sid = ?`,
		managed, set.LimitMinutes, set.From, set.To, set.ResetHour, deviceID, sid)
	return err
}

// --- обмен с агентом

// saveReports сохраняет отчёт и возвращает правила для агента.
func (s *Server) saveReports(d Device, reports []protocol.UserReport) ([]protocol.UserRules, error) {
	known, err := s.store.Users(d.ID)
	if err != nil {
		return nil, err
	}
	before := map[string]User{}
	for _, u := range known {
		before[u.SID] = u
	}
	for _, r := range reports {
		old, seen := before[r.SID]
		if !sidPattern.MatchString(r.SID) || (!seen && len(before) >= maxUsers) {
			continue
		}
		r.Name = clip(r.Name, 100)
		if stateNames[r.State] == "" {
			r.State = ""
		}
		before[r.SID] = old
		if err := s.store.SaveReport(d.ID, r); err != nil {
			return nil, err
		}
		if err := s.store.SaveAppReports(d.ID, r.SID, cleanApps(r.Apps)); err != nil {
			return nil, err
		}
		if old.Managed && r.State != old.State && old.State != "" && r.State != "" {
			s.event("агент", d.Name, r.Name+": "+stateNames[r.State])
		}
	}
	apps, err := s.store.AppRules(d.ID)
	if err != nil {
		return nil, err
	}
	out := []protocol.UserRules{}
	for _, u := range known {
		if u.Managed {
			out = append(out, protocol.UserRules{SID: u.SID, Settings: u.Settings, Apps: apps[u.SID]})
		}
	}
	return out, nil
}

var stateNames = map[rules.State]string{
	rules.Allowed:  "можно пользоваться",
	rules.Extended: "действует продление",
	rules.Limit:    "дневной лимит исчерпан",
	rules.Hours:    "сейчас запрещённое время",
	rules.Locked:   "закрыт из панели",
}

// --- действия родителя

func (s *Server) findUser(w http.ResponseWriter, r *http.Request) (Device, User, bool) {
	d, ok := s.findDevice(w, r)
	if !ok {
		return d, User{}, false
	}
	u, err := s.store.User(d.ID, r.PathValue("sid"))
	if errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return d, u, false
	}
	if err != nil {
		s.fail(w, err)
		return d, u, false
	}
	return d, u, true
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findUser(w, r)
	if !ok {
		return
	}
	set, err := parseSettings(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	managed := r.FormValue("managed") != ""
	if err := s.store.SaveSettings(d.ID, u.SID, managed, set); err != nil {
		s.fail(w, err)
		return
	}
	if managed != u.Managed || set != u.Settings {
		text := u.Name + ": контроль выключен"
		if managed {
			text = u.Name + ": " + describe(set)
		}
		s.event("веб", d.Name, text)
	}
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

func parseSettings(r *http.Request) (set rules.Settings, err error) {
	number := func(name string, empty int) int {
		v := strings.TrimSpace(r.FormValue(name))
		if v == "" {
			return empty
		}
		n, e := strconv.Atoi(v)
		if e != nil {
			err = fmt.Errorf("ожидалось число: %q", clip(v, 20))
		}
		return n
	}
	clock := func(name string) (int, bool) {
		v := r.FormValue(name)
		if v == "" {
			return 0, false
		}
		t, e := time.Parse("15:04", v)
		if e != nil {
			err = fmt.Errorf("ожидалось время: %q", clip(v, 20))
		}
		return t.Hour()*60 + t.Minute(), true
	}
	set.LimitMinutes = number("hours", 0)*60 + number("minutes", 0)
	set.ResetHour = number("reset", defaultReset)
	from, hasFrom := clock("from")
	to, hasTo := clock("to")
	if hasFrom != hasTo {
		return set, errors.New("укажите и начало, и конец разрешённых часов или оставьте оба поля пустыми")
	}
	set.From, set.To = from, to
	if err != nil {
		return set, err
	}
	return set, set.Validate()
}

func (s *Server) extend(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findUser(w, r)
	if !ok {
		return
	}
	minutes, err := strconv.Atoi(r.FormValue("minutes"))
	if err != nil || minutes < 1 || minutes > rules.MaxExtension {
		http.Error(w, "укажите время от 1 до 720 минут", http.StatusBadRequest)
		return
	}
	if !u.Managed {
		http.Error(w, "сначала включите контроль для этого пользователя", http.StatusConflict)
		return
	}
	label := fmt.Sprintf("%s: продление на %d мин", u.Name, minutes)
	if err := s.store.AddCommand(d.ID, protocol.Command{Type: protocol.CommandExtend, Text: label, SID: u.SID, Minutes: minutes}); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, label)
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

// lock закрывает компьютер, пока родитель его не откроет.
func (s *Server) lock(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findManaged(w, r)
	if !ok {
		return
	}
	c := protocol.Command{Type: protocol.CommandLock, Text: u.Name + ": закрыть компьютер", SID: u.SID}
	switch r.FormValue("locked") {
	case "1":
	case "0":
		c.Type, c.Text = protocol.CommandUnlock, u.Name+": открыть компьютер"
	default:
		http.Error(w, "непонятно, закрыть или открыть", http.StatusBadRequest)
		return
	}
	if err := s.store.AddCommand(d.ID, c); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, c.Text)
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

// fillLocks учитывает команды, до которых компьютер ещё не дошёл: кнопка должна
// показывать решение родителя сразу.
func (s *Server) fillLocks(deviceID string, users []User) error {
	pending, err := s.store.PendingLocks(deviceID)
	if err != nil {
		return err
	}
	for i := range users {
		if locked, ok := pending[users[i].SID]; ok {
			users[i].LockPending = locked != users[i].Locked
			users[i].Locked = locked
		}
	}
	return nil
}

// --- показ

func describe(s rules.Settings) string {
	limit, hours := "без лимита", "в любые часы"
	if s.LimitMinutes > 0 {
		limit = "лимит " + span(int64(s.LimitMinutes)*60)
	}
	if s.From != s.To {
		hours = "с " + clockText(s.From) + " до " + clockText(s.To)
	}
	return fmt.Sprintf("%s, %s, сброс в %d:00", limit, hours, s.ResetHour)
}

func clockText(minute int) string { return fmt.Sprintf("%02d:%02d", minute/60, minute%60) }

// span пишет длительность словами: «1 ч 20 мин».
func span(seconds int64) string {
	h, m := seconds/3600, seconds%3600/60
	switch {
	case seconds > 0 && seconds < 60:
		return "меньше минуты"
	case h == 0:
		return fmt.Sprintf("%d мин", m)
	case m == 0:
		return fmt.Sprintf("%d ч", h)
	}
	return fmt.Sprintf("%d ч %d мин", h, m)
}

// Методы для шаблона.

func (u User) StateText() string {
	if u.State == "" {
		return "ждём ответа компьютера"
	}
	return stateNames[u.State]
}
func (u User) Blocked() bool       { return u.State.Blocked() }
func (u User) HasHours() bool      { return u.From != u.To }
func (u User) FromText() string    { return clockText(u.From) }
func (u User) ToText() string      { return clockText(u.To) }
func (u User) LimitHours() int     { return u.LimitMinutes / 60 }
func (u User) LimitRest() int      { return u.LimitMinutes % 60 }
func (u User) LimitSeconds() int64 { return int64(u.LimitMinutes) * 60 }

// ExtendChoices: кнопки быстрого продления, минуты.
func (u User) ExtendChoices() []int { return []int{15, 30, 60} }
