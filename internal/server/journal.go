package server

import (
	"bytes"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

const (
	defaultKeepDays = 90
	maxKeepDays     = 3650
	shownEvents     = 200
	maxDayReports   = 100
	// maxDaySeconds: в сутках бывает 25 часов, больше прислать нельзя.
	maxDaySeconds = 25 * 60 * 60
)

type Event struct {
	CreatedAt            int64
	Source, Device, Text string
}

// Day: время одного пользователя за один день.
type Day struct {
	Date, Device, User  string
	Active, Extra, Idle int64 // секунды
	// Power: сколько в этот день проработал сам компьютер, 0: неизвестно.
	Power int64
	Apps  []DayApp

	deviceID, sid string
}

type DayApp struct {
	Name, Path string
	Seconds    int64
}

func (d Day) Total() int64 { return d.Active + d.Extra }

// Title: «вт, 29.12.2026».
func (d Day) Title() string {
	t, err := time.Parse(time.DateOnly, d.Date)
	if err != nil {
		return d.Date
	}
	return [...]string{"вс", "пн", "вт", "ср", "чт", "пт", "сб"}[t.Weekday()] + ", " + t.Format("02.01.2006")
}

// --- хранение

// KeepDays: сколько дней хранится журнал.
func (s *Store) KeepDays() (days int, err error) {
	err = s.db.QueryRow(`SELECT CAST(value AS INTEGER) FROM settings WHERE key = 'journal_days'`).Scan(&days)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultKeepDays, nil
	}
	return days, err
}

func (s *Store) SetKeepDays(days int) error {
	if _, err := s.db.Exec(`INSERT INTO settings VALUES ('journal_days', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, strconv.Itoa(days)); err != nil {
		return err
	}
	return s.purge()
}

// purge удаляет всё, что старше срока хранения.
func (s *Store) purge() error {
	days, err := s.KeepDays()
	if err != nil {
		return err
	}
	edge := s.now().AddDate(0, 0, -days)
	if _, err := s.db.Exec(`DELETE FROM events WHERE created_at < ?`, edge.Unix()); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM vouchers WHERE max(expires_at, used_at, cancelled_at) < ?`, edge.Unix()); err != nil {
		return err
	}
	for _, table := range []string{"days", "app_days", "power_days"} {
		if _, err := s.db.Exec(`DELETE FROM `+table+` WHERE day < ?`, edge.Format(time.DateOnly)); err != nil {
			return err
		}
	}
	return nil
}

// LogAgent записывает события, накопленные агентом. Уже полученные пропускает:
// если ответ сервера потерялся, агент пришлёт их ещё раз.
func (s *Store) LogAgent(d Device, events []protocol.AgentEvent) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var last int64
	if err := tx.QueryRow(`SELECT last_event FROM devices WHERE id = ?`, d.ID).Scan(&last); err != nil {
		return err
	}
	now := s.now().Unix()
	for _, e := range events {
		if e.ID <= last {
			continue
		}
		last = e.ID
		if _, err := tx.Exec(`INSERT INTO events (created_at, source, device, text) VALUES (?, 'агент', ?, ?)`, min(e.Time, now), d.Name, clip(e.Text, 300)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE devices SET last_event = ? WHERE id = ?`, last, d.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.purge()
}

func (s *Store) Log(source, device, text string) error {
	if err := s.purge(); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO events (created_at, source, device, text) VALUES (?, ?, ?, ?)`, s.now().Unix(), source, device, text)
	return err
}

// SaveDays записывает итоги дней. За день время только растёт, поэтому из двух
// отчётов верен больший: повтор или потерянный учёт на компьютере ничего не испортят.
func (s *Store) SaveDays(deviceID string, days []protocol.DayReport) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range days {
		if d.ActiveSeconds+d.ExtraSeconds+d.IdleSeconds == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO days (device_id, sid, day, active, extra, idle) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(device_id, sid, day) DO UPDATE SET active = max(active, excluded.active), extra = max(extra, excluded.extra), idle = max(idle, excluded.idle)`,
			deviceID, d.SID, d.Day, d.ActiveSeconds, d.ExtraSeconds, d.IdleSeconds); err != nil {
			return err
		}
		for _, a := range d.Apps {
			if _, err := tx.Exec(`INSERT INTO app_days (device_id, sid, day, app_key, path, name, seconds) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(device_id, sid, day, app_key) DO UPDATE SET path = excluded.path, name = excluded.name, seconds = excluded.seconds WHERE excluded.seconds > seconds`,
				deviceID, d.SID, d.Day, rules.AppKey(a.Path), a.Path, a.Name, a.Seconds); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// SavePower записывает, когда компьютер включили и сколько он проработал по дням.
func (s *Store) SavePower(deviceID string, p protocol.PowerReport) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var today protocol.PowerDay
	for _, d := range p.Days {
		if !d.Final {
			today = d
		}
		if d.Seconds == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO power_days (device_id, day, seconds) VALUES (?, ?, ?)
			ON CONFLICT(device_id, day) DO UPDATE SET seconds = max(seconds, excluded.seconds)`, deviceID, d.Day, d.Seconds); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE devices SET power_since = ?, power_day = ?, power_today = ? WHERE id = ?`, p.Since, today.Day, today.Seconds, deviceID); err != nil {
		return err
	}
	return tx.Commit()
}

// PowerDay: сколько компьютер проработал за день.
type PowerDay struct {
	Date, Device string
	Seconds      int64

	deviceID string
}

// PowerDays возвращает работу компьютеров по дням начиная с дня since, новые сверху.
func (s *Store) PowerDays(since string) ([]PowerDay, error) {
	rows, err := s.db.Query(`SELECT p.device_id, p.day, v.name, p.seconds FROM power_days p JOIN devices v ON v.id = p.device_id
		WHERE p.day >= ? ORDER BY p.day DESC, v.name, p.device_id`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PowerDay
	for rows.Next() {
		var d PowerDay
		if err := rows.Scan(&d.deviceID, &d.Date, &d.Device, &d.Seconds); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Events возвращает записи начиная с since, новые сверху. limit 0: все.
func (s *Store) Events(since int64, limit int) ([]Event, error) {
	if limit == 0 {
		limit = -1
	}
	rows, err := s.db.Query(`SELECT created_at, source, device, text FROM events WHERE created_at >= ? ORDER BY created_at DESC, id DESC LIMIT ?`, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.CreatedAt, &e.Source, &e.Device, &e.Text); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Days возвращает время по дням начиная с дня since, новые сверху.
func (s *Store) Days(since string) ([]Day, error) {
	rows, err := s.db.Query(`SELECT d.device_id, d.sid, d.day, v.name, u.name, d.active, d.extra, d.idle
		FROM days d JOIN devices v ON v.id = d.device_id JOIN users u ON u.device_id = d.device_id AND u.sid = d.sid
		WHERE d.day >= ? ORDER BY d.day DESC, u.name, v.name, d.sid`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Day
	index := map[[3]string]int{}
	for rows.Next() {
		var d Day
		if err := rows.Scan(&d.deviceID, &d.sid, &d.Date, &d.Device, &d.User, &d.Active, &d.Extra, &d.Idle); err != nil {
			return nil, err
		}
		index[[3]string{d.deviceID, d.sid, d.Date}] = len(out)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // соединение с базой одно, следующий запрос ждал бы его вечно

	apps, err := s.db.Query(`SELECT device_id, sid, day, name, path, seconds FROM app_days WHERE day >= ? ORDER BY seconds DESC, name`, since)
	if err != nil {
		return nil, err
	}
	defer apps.Close()
	for apps.Next() {
		var key [3]string
		var a DayApp
		if err := apps.Scan(&key[0], &key[1], &key[2], &a.Name, &a.Path, &a.Seconds); err != nil {
			return nil, err
		}
		if i, ok := index[key]; ok {
			out[i].Apps = append(out[i].Apps, a)
		}
	}
	if err := apps.Err(); err != nil {
		return nil, err
	}
	apps.Close()
	power, err := s.PowerDays(since)
	if err != nil {
		return nil, err
	}
	for i := range out {
		for _, p := range power {
			if p.deviceID == out[i].deviceID && p.Date == out[i].Date {
				out[i].Power = p.Seconds
			}
		}
	}
	return out, nil
}

// --- обмен с агентом

// cleanDays отбрасывает из отчёта всё, что не похоже на день из жизни.
func (s *Server) cleanDays(days []protocol.DayReport, known []User) []protocol.DayReport {
	sids := map[string]bool{}
	for _, u := range known {
		sids[u.SID] = true
	}
	latest := s.store.now().AddDate(0, 0, 2).Format(time.DateOnly) // часовой пояс может отличаться
	seconds := func(n int64) int64 { return min(max(n, 0), maxDaySeconds) }
	var out []protocol.DayReport
	for _, d := range days {
		t, err := time.Parse(time.DateOnly, d.Day)
		if err != nil || !sids[d.SID] || t.Format(time.DateOnly) > latest || len(out) >= maxDayReports {
			continue
		}
		d.ActiveSeconds, d.ExtraSeconds, d.IdleSeconds = seconds(d.ActiveSeconds), seconds(d.ExtraSeconds), seconds(d.IdleSeconds)
		var apps []protocol.DayApp
		for _, a := range d.Apps {
			if !rules.ValidAppPath(a.Path) || a.Seconds <= 0 || len(apps) >= maxAppReports {
				continue
			}
			if a.Name = clip(strings.TrimSpace(a.Name), maxAppName); a.Name == "" {
				a.Name = baseName(a.Path)
			}
			a.Seconds = seconds(a.Seconds)
			apps = append(apps, a)
		}
		d.Apps = apps
		out = append(out, d)
	}
	return out
}

// cleanPower отбрасывает из отчёта о работе компьютера невозможное.
func (s *Server) cleanPower(p protocol.PowerReport) protocol.PowerReport {
	now := s.store.now()
	if p.Since > now.Add(time.Hour).Unix() || p.Since < now.AddDate(-1, 0, 0).Unix() {
		p.Since = 0
	}
	latest := now.AddDate(0, 0, 2).Format(time.DateOnly)
	var days []protocol.PowerDay
	for _, d := range p.Days {
		t, err := time.Parse(time.DateOnly, d.Day)
		if err != nil || t.Format(time.DateOnly) > latest || len(days) >= maxDayReports {
			continue
		}
		d.Seconds = min(max(d.Seconds, 0), maxDaySeconds)
		days = append(days, d)
	}
	p.Days = days
	return p
}

// --- страница

type period struct {
	Key, Name string
	days      int
}

var periods = []period{{"day", "Сегодня", 1}, {"week", "Неделя", 7}, {"month", "Месяц", 30}, {"all", "Всё", 0}}

// journalRange читает из запроса период. День начинается в 4:00, как и сброс
// лимита по умолчанию: ночь относится к прошедшему дню.
func (s *Server) journalRange(r *http.Request) (p period, since int64, day string) {
	p = periods[1]
	for _, x := range periods {
		if x.Key == r.FormValue("period") {
			p = x
		}
	}
	if p.days == 0 {
		return p, 0, ""
	}
	t := s.store.now().Add(-defaultReset*time.Hour).AddDate(0, 0, 1-p.days)
	return p, time.Date(t.Year(), t.Month(), t.Day(), defaultReset, 0, 0, 0, t.Location()).Unix(), t.Format(time.DateOnly)
}

func (s *Server) journal(w http.ResponseWriter, r *http.Request) {
	p, since, day := s.journalRange(r)
	events, err := s.store.Events(since, shownEvents+1)
	if err != nil {
		s.fail(w, err)
		return
	}
	days, err := s.store.Days(day)
	if err != nil {
		s.fail(w, err)
		return
	}
	keep, err := s.store.KeepDays()
	if err != nil {
		s.fail(w, err)
		return
	}
	devices := map[string]bool{}
	for _, d := range days {
		devices[d.deviceID] = true
	}
	more := len(events) > shownEvents
	s.render(w, http.StatusOK, "journal", struct {
		Anonymous   bool
		Periods     []period
		Period      period
		Events      []Event
		More        bool
		Shown       int
		Days        []Day
		ManyDevices bool
		Keep, Max   int
	}{false, periods, p, events[:min(len(events), shownEvents)], more, shownEvents, days, len(devices) > 1, keep, maxKeepDays})
}

func (s *Server) saveKeepDays(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(strings.TrimSpace(r.FormValue("days")))
	if err != nil || days < 1 || days > maxKeepDays {
		http.Error(w, fmt.Sprintf("укажите срок от 1 до %d дней", maxKeepDays), http.StatusBadRequest)
		return
	}
	old, err := s.store.KeepDays()
	if err != nil {
		s.fail(w, err)
		return
	}
	if days != old {
		if err := s.store.SetKeepDays(days); err != nil {
			s.fail(w, err)
			return
		}
		s.event("веб", "", fmt.Sprintf("Срок хранения журнала: %d дн. → %d дн.", old, days))
	}
	http.Redirect(w, r, "/settings#journal", http.StatusSeeOther)
}

// --- выгрузка

func (s *Server) eventsCSV(w http.ResponseWriter, r *http.Request) {
	p, since, _ := s.journalRange(r)
	events, err := s.store.Events(since, 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	rows := [][]string{{"Время", "Компьютер", "Событие", "Источник"}}
	for _, e := range events {
		rows = append(rows, []string{time.Unix(e.CreatedAt, 0).Format("02.01.2006 15:04:05"), e.Device, e.Text, e.Source})
	}
	s.sendCSV(w, "events", p, rows)
}

func (s *Server) timeCSV(w http.ResponseWriter, r *http.Request) {
	p, _, day := s.journalRange(r)
	days, err := s.store.Days(day)
	if err != nil {
		s.fail(w, err)
		return
	}
	rows := [][]string{{"Дата", "Компьютер", "Пользователь", "Что", "Программа", "Время", "Путь"}}
	for _, d := range days {
		date := d.Date
		if t, err := time.Parse(time.DateOnly, d.Date); err == nil {
			date = t.Format("02.01.2006")
		}
		add := func(what, app string, seconds int64, path string) {
			rows = append(rows, []string{date, d.Device, d.User, what, app, clockSpan(seconds), path})
		}
		add("За компьютером", "", d.Total(), "")
		add("Из них по продлению", "", d.Extra, "")
		add("Простой", "", d.Idle, "")
		for _, a := range d.Apps {
			add("Программа", a.Name, a.Seconds, a.Path)
		}
	}
	power, err := s.store.PowerDays(day)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, d := range power {
		date := d.Date
		if t, err := time.Parse(time.DateOnly, d.Date); err == nil {
			date = t.Format("02.01.2006")
		}
		rows = append(rows, []string{date, d.Device, "", "Компьютер включён", "", clockSpan(d.Seconds), ""})
	}
	s.sendCSV(w, "time", p, rows)
}

// clockSpan: длительность, которую Excel поймёт как время и сможет сложить.
func clockSpan(seconds int64) string {
	return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds%3600/60, seconds%60)
}

// sendCSV пишет файл так, чтобы его сразу открыл Excel с русскими настройками:
// с меткой UTF-8 и точкой с запятой между столбцами.
func (s *Server) sendCSV(w http.ResponseWriter, kind string, p period, rows [][]string) {
	var b bytes.Buffer
	b.WriteString("\ufeff")
	c := csv.NewWriter(&b)
	c.Comma, c.UseCRLF = ';', true
	for _, row := range rows {
		for i := range row {
			row[i] = plainCell(row[i])
		}
		c.Write(row)
	}
	c.Flush()
	if err := c.Error(); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", "", "Журнал выгружен в CSV")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="zontik-%s-%s-%s.csv"`, kind, p.Key, s.store.now().Format(time.DateOnly)))
	b.WriteTo(w)
}

// plainCell не даёт Excel принять текст за формулу. Название программы берётся из
// её файла, а файл мог подсунуть кто угодно.
func plainCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
