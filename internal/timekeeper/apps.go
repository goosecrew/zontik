package timekeeper

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
)

// maxApps: столько программ помним у пользователя. Сверх этого забываем те, что
// давно не открывали: список нужен, чтобы родителю не искать путь к exe.
const maxApps = 60

type app struct {
	Path  string         `json:"path"`
	Name  string         `json:"name"`
	Seen  time.Time      `json:"seen,omitzero"`
	Usage rules.AppUsage `json:"usage"`
}

// AppView: состояние ограниченной программы для показа на экране.
type AppView struct {
	// Path: где программу видели в последний раз, по нему окна узнают её.
	Key, Path, Name string
	rules.Status
	// Opens: когда программа откроется сама. Нулевое время: она запрещена.
	Opens time.Time
	// Limit: время за день конечно, к нему можно прибавить.
	Limit bool
}

// roll начинает новый день. Программы сбрасываются вместе с общим временем.
func (u *user) roll(now time.Time) {
	day := u.Usage.Day
	u.Usage.Roll(*u.Rules, now)
	if u.Usage.Day != day {
		for _, a := range u.Apps {
			a.Usage = rules.AppUsage{}
		}
	}
}

func (u *user) appRule(key string) (rules.App, bool) {
	for _, r := range u.AppRules {
		if rules.AppKey(r.Path) == key {
			return r, true
		}
	}
	return rules.App{}, false
}

// usage заводит учёт программы, если его ещё нет.
func (u *user) usage(key, path, name string) *app {
	a := u.Apps[key]
	if a == nil {
		if u.Apps == nil {
			u.Apps = map[string]*app{}
		}
		a = &app{Path: path, Name: name}
		u.Apps[key] = a
	}
	return a
}

// spendApp засчитывает время программе на переднем плане. Вызывать до учёта
// общего времени: пока компьютер закрыт, программы времени не тратят.
func (u *user) spendApp(s session.Session, now time.Time, step time.Duration) {
	if !rules.ValidAppPath(s.App) {
		return
	}
	u.app = rules.AppKey(s.App)
	a := u.usage(u.app, s.App, s.AppName)
	a.Path, a.Seen = s.App, now.UTC()
	if s.AppName != "" {
		a.Name = s.AppName
	}
	if !u.Usage.Status(*u.Rules, now).State.Blocked() {
		rule, _ := u.appRule(u.app)
		a.Usage.Spend(rule, *u.Rules, now, step)
	}
	u.forget()
}

func (u *user) forget() {
	for len(u.Apps) > maxApps {
		oldest := ""
		for key, a := range u.Apps {
			if _, limited := u.appRule(key); !limited && (oldest == "" || a.Seen.Before(u.Apps[oldest].Seen)) {
				oldest = key
			}
		}
		if oldest == "" {
			return
		}
		delete(u.Apps, oldest)
	}
}

// extend продлевает время программы path или, если путь пуст, всего компьютера.
// Возвращает название программы.
func (u *user) extend(path string, g rules.Grant, now time.Time) (string, error) {
	u.roll(now)
	if path == "" {
		if g.Until != "" || g.Limit {
			return "", errors.New("Для компьютера можно указать только минуты.")
		}
		return "", u.Usage.Extend(*u.Rules, now, g.Minutes)
	}
	key := rules.AppKey(path)
	rule, ok := u.appRule(key)
	if !ok {
		return "", errors.New("Этой программы уже нет в списке ограничений.")
	}
	return rule.Name, u.usage(key, rule.Path, rule.Name).Usage.Extend(rule, *u.Rules, now, g)
}

func (u *user) appViews(now time.Time) []AppView {
	var out []AppView
	for _, r := range u.AppRules {
		if !r.Limited() {
			continue
		}
		v := AppView{Key: rules.AppKey(r.Path), Path: r.Path, Name: r.Name, Limit: r.Banned || r.LimitMinutes > 0}
		var use rules.AppUsage
		if a := u.Apps[v.Key]; a != nil {
			v.Path, use = a.Path, a.Usage
		}
		v.Status = use.Status(r, *u.Rules, now)
		if v.State.Blocked() {
			v.Opens = use.Opens(r, *u.Rules, now)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// appReports описывает программы для панели: сначала те, что открывали последними.
func (u *user) appReports(now time.Time) []protocol.AppReport {
	type item struct {
		protocol.AppReport
		seen time.Time
	}
	var list []item
	limited := map[string]bool{}
	for _, v := range u.appViews(now) {
		limited[v.Key] = true
		r := protocol.AppReport{Path: v.Path, Name: v.Name, State: v.State, RemainingSeconds: -1}
		if v.Remaining != rules.Unlimited {
			r.RemainingSeconds = int64(v.Remaining / time.Second)
		}
		var seen time.Time
		if a := u.Apps[v.Key]; a != nil {
			r.UsedSeconds, seen = a.used(), a.Seen
		}
		r.Active = v.Key == u.app
		list = append(list, item{r, seen})
	}
	for key, a := range u.Apps {
		if !limited[key] {
			list = append(list, item{protocol.AppReport{Path: a.Path, Name: a.Name, Active: key == u.app, UsedSeconds: a.used()}, a.Seen})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].seen.Equal(list[j].seen) {
			return list[i].seen.After(list[j].seen)
		}
		return list[i].Path < list[j].Path
	})
	var out []protocol.AppReport
	for _, i := range list {
		out = append(out, i.AppReport)
	}
	return out
}

func (a *app) used() int64 { return int64((a.Usage.Active + a.Usage.Extra) / time.Second) }
