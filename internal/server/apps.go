package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

const (
	maxAppRules   = 50
	maxAppReports = 120
	maxAppName    = 100
)

// UserApp: программа на странице ребёнка: ограничения и то, что сообщил агент.
type UserApp struct {
	rules.App
	Report protocol.AppReport
}

// --- хранение

// AppRules возвращает ограничения программ всех пользователей компьютера, по SID.
func (s *Store) AppRules(deviceID string) (map[string][]rules.App, error) {
	rows, err := s.db.Query(`SELECT sid, path, name, limit_minutes, from_minute, to_minute, banned FROM app_rules WHERE device_id = ? ORDER BY sid, app_key`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]rules.App{}
	for rows.Next() {
		var sid string
		var a rules.App
		if err := rows.Scan(&sid, &a.Path, &a.Name, &a.LimitMinutes, &a.From, &a.To, &a.Banned); err != nil {
			return nil, err
		}
		out[sid] = append(out[sid], a)
	}
	return out, rows.Err()
}

func (s *Store) SaveAppRule(deviceID, sid string, a rules.App) error {
	_, err := s.db.Exec(`INSERT INTO app_rules (device_id, sid, app_key, path, name, limit_minutes, from_minute, to_minute, banned)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(device_id, sid, app_key) DO UPDATE SET path = excluded.path, name = excluded.name, limit_minutes = excluded.limit_minutes,
			from_minute = excluded.from_minute, to_minute = excluded.to_minute, banned = excluded.banned`,
		deviceID, sid, rules.AppKey(a.Path), a.Path, a.Name, a.LimitMinutes, a.From, a.To, a.Banned)
	return err
}

func (s *Store) DeleteAppRule(deviceID, sid, key string) error {
	_, err := s.db.Exec(`DELETE FROM app_rules WHERE device_id = ? AND sid = ? AND app_key = ?`, deviceID, sid, key)
	return err
}

// SaveAppReports хранит последний отчёт целиком: нужен только он.
func (s *Store) SaveAppReports(deviceID, sid string, apps []protocol.AppReport) error {
	b, err := json.Marshal(apps)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO app_reports (device_id, sid, report) VALUES (?, ?, ?)
		ON CONFLICT(device_id, sid) DO UPDATE SET report = excluded.report`, deviceID, sid, string(b))
	return err
}

func (s *Store) AppReports(deviceID string) (map[string][]protocol.AppReport, error) {
	rows, err := s.db.Query(`SELECT sid, report FROM app_reports WHERE device_id = ?`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]protocol.AppReport{}
	for rows.Next() {
		var sid, report string
		if err := rows.Scan(&sid, &report); err != nil {
			return nil, err
		}
		var list []protocol.AppReport
		if err := json.Unmarshal([]byte(report), &list); err != nil {
			return nil, err
		}
		out[sid] = list
	}
	return out, rows.Err()
}

// --- обмен с агентом

// cleanApps отбрасывает из отчёта всё, что не похоже на программу.
func cleanApps(list []protocol.AppReport) []protocol.AppReport {
	out := []protocol.AppReport{}
	for _, a := range list {
		if !rules.ValidAppPath(a.Path) || len(out) >= maxAppReports {
			continue
		}
		if appStates[a.State] == "" {
			a.State = ""
		}
		if a.Name = clip(strings.TrimSpace(a.Name), maxAppName); a.Name == "" {
			a.Name = baseName(a.Path)
		}
		out = append(out, a)
	}
	return out
}

func baseName(path string) string {
	name := path[strings.LastIndex(path, `\`)+1:]
	return name[:len(name)-len(".exe")]
}

var appStates = map[rules.State]string{
	rules.Allowed:  "можно пользоваться",
	rules.Extended: "действует продление",
	rules.Grace:    "лимит вышел, идут минуты на завершение",
	rules.Limit:    "лимит вышел",
	rules.Hours:    "сейчас запрещённые часы",
	rules.Banned:   "запрещена",
}

// --- страница

// fillApps добавляет пользователям их программы.
func (s *Server) fillApps(deviceID string, users []User) error {
	all, err := s.store.AppRules(deviceID)
	if err != nil {
		return err
	}
	reports, err := s.store.AppReports(deviceID)
	if err != nil {
		return err
	}
	for i := range users {
		u := &users[i]
		byKey := map[string]protocol.AppReport{}
		limited := map[string]bool{}
		for _, r := range reports[u.SID] {
			byKey[rules.AppKey(r.Path)] = r
			if r.Active {
				u.Current = r.Name
			}
		}
		for _, a := range all[u.SID] {
			key := rules.AppKey(a.Path)
			limited[key] = true
			r := byKey[key]
			if r.Active {
				u.Current = a.Name
			}
			u.Apps = append(u.Apps, UserApp{a, r})
		}
		sort.SliceStable(u.Apps, func(i, j int) bool {
			return strings.ToLower(u.Apps[i].Name) < strings.ToLower(u.Apps[j].Name)
		})
		for _, r := range reports[u.SID] {
			if !limited[rules.AppKey(r.Path)] {
				u.Seen = append(u.Seen, r)
			}
		}
	}
	return nil
}

// ID годится для атрибута id: в пути к программе бывает что угодно.
func (a UserApp) ID() string { return hash(rules.AppKey(a.Path))[:12] }

func (a UserApp) Closed() bool { return a.Report.State.Blocked() }

func (a UserApp) StateText() string {
	r := a.Report
	switch {
	case r.State == "":
		return "ждём ответа компьютера"
	case r.State == rules.Allowed && r.RemainingSeconds >= 0:
		return "осталось " + span(r.RemainingSeconds)
	case (r.State == rules.Extended || r.State == rules.Grace) && r.RemainingSeconds >= 0:
		return appStates[r.State] + ", осталось " + span(r.RemainingSeconds)
	}
	return appStates[r.State]
}

func (a UserApp) RuleText() string { return describeApp(a.App) }

// Capped: есть дневной лимит, к нему можно прибавить.
func (a UserApp) Capped() bool     { return a.Banned || a.LimitMinutes > 0 }
func (a UserApp) HasHours() bool   { return a.From != a.To }
func (a UserApp) FromText() string { return clockText(a.From) }
func (a UserApp) ToText() string   { return clockText(a.To) }
func (a UserApp) LimitHours() int  { return a.LimitMinutes / 60 }
func (a UserApp) LimitRest() int   { return a.LimitMinutes % 60 }

func describeApp(a rules.App) string {
	if a.Banned {
		return "запрещена"
	}
	var parts []string
	if a.LimitMinutes > 0 {
		parts = append(parts, span(int64(a.LimitMinutes)*60)+" в день")
	}
	if a.From != a.To {
		parts = append(parts, "с "+clockText(a.From)+" до "+clockText(a.To))
	}
	return strings.Join(parts, ", ")
}

// --- действия родителя

// findManaged находит пользователя и проверяет, что он под контролем.
func (s *Server) findManaged(w http.ResponseWriter, r *http.Request) (Device, User, bool) {
	d, u, ok := s.findUser(w, r)
	if ok && !u.Managed {
		http.Error(w, "сначала включите контроль для этого пользователя", http.StatusConflict)
		return d, u, false
	}
	return d, u, ok
}

// findApp ищет ограничение по пути из формы.
func (s *Server) findApp(w http.ResponseWriter, r *http.Request, d Device, u User) (rules.App, bool) {
	all, err := s.store.AppRules(d.ID)
	if err != nil {
		s.fail(w, err)
		return rules.App{}, false
	}
	key := rules.AppKey(r.FormValue("path"))
	for _, a := range all[u.SID] {
		if rules.AppKey(a.Path) == key {
			return a, true
		}
	}
	http.Error(w, "этой программы уже нет в списке", http.StatusNotFound)
	return rules.App{}, false
}

func (s *Server) saveApp(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findManaged(w, r)
	if !ok {
		return
	}
	set, err := parseSettings(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a := rules.App{Path: strings.Trim(strings.TrimSpace(r.FormValue("path")), `"`), LimitMinutes: set.LimitMinutes, From: set.From, To: set.To, Banned: r.FormValue("banned") != ""}
	if seen := r.FormValue("seen"); seen != "" {
		a.Path = seen
	}
	if err := a.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !a.Limited() {
		http.Error(w, "задайте лимит, разрешённые часы или запрет", http.StatusBadRequest)
		return
	}
	all, err := s.store.AppRules(d.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	reports, err := s.store.AppReports(d.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	key, known := rules.AppKey(a.Path), false
	a.Name = clip(strings.TrimSpace(r.FormValue("name")), maxAppName)
	for _, old := range all[u.SID] {
		if rules.AppKey(old.Path) == key {
			known = true
			if a.Name == "" {
				a.Name = old.Name
			}
		}
	}
	for _, rep := range reports[u.SID] {
		if a.Name == "" && rules.AppKey(rep.Path) == key {
			a.Name = rep.Name
		}
	}
	if a.Name == "" {
		a.Name = baseName(a.Path)
	}
	if !known && len(all[u.SID]) >= maxAppRules {
		http.Error(w, "слишком много программ в списке", http.StatusConflict)
		return
	}
	if err := s.store.SaveAppRule(d.ID, u.SID, a); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, fmt.Sprintf("%s: %s, %s", u.Name, a.Name, describeApp(a)))
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

func (s *Server) deleteApp(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findUser(w, r)
	if !ok {
		return
	}
	a, ok := s.findApp(w, r, d, u)
	if !ok {
		return
	}
	if err := s.store.DeleteAppRule(d.ID, u.SID, rules.AppKey(a.Path)); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, fmt.Sprintf("%s: %s, ограничения сняты", u.Name, a.Name))
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

func (s *Server) extendApp(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findManaged(w, r)
	if !ok {
		return
	}
	a, ok := s.findApp(w, r, d, u)
	if !ok {
		return
	}
	g, err := parseGrant(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	label := fmt.Sprintf("%s: %s, %s", u.Name, a.Name, g)
	if err := s.store.AddCommand(d.ID, protocol.Command{Type: protocol.CommandExtendApp, Text: label, SID: u.SID, App: a.Path, Grant: &g}); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, label)
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

func parseGrant(r *http.Request) (g rules.Grant, err error) {
	kind := r.FormValue("kind")
	if kind == "until" {
		if g.Until = r.FormValue("until"); g.Until == "" {
			return g, errors.New("укажите, до которого часа")
		}
		return g, g.Validate()
	}
	if g.Minutes, err = strconv.Atoi(r.FormValue("minutes")); err != nil {
		return g, errors.New("укажите время от 1 до 720 минут")
	}
	g.Limit = kind == "limit"
	return g, g.Validate()
}
