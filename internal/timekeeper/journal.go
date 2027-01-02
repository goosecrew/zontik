package timekeeper

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
)

const (
	// gone: столько пользователя не должно быть, чтобы считать, что он вышел.
	// Сеанс может пропасть на секунду, когда Windows не ответила на запрос.
	gone = 30 * time.Second
	// maxPast: столько завершённых дней храним на диске без связи с сервером.
	maxPast = 60
	// daysPerSync ограничивает размер одного запроса после долгой разлуки.
	daysPerSync = 7
	// powerGap: если замеров не было дольше, компьютер выключали или он спал.
	// Перезапуск агента и обновление укладываются в меньшее время.
	powerGap = 2 * time.Minute
	// defaultReset: с какого часа считается день компьютера, пока контроль ни для
	// кого не включён.
	defaultReset = 4
)

// power: работа самого компьютера, кто бы за ним ни сидел.
type power struct {
	// Since: когда компьютер включили или он проснулся. Seen: последний замер.
	Since time.Time `json:"since,omitzero"`
	Seen  time.Time `json:"seen,omitzero"`
	// On: сколько он проработал за день Day. Past: прошлые дни, которых ещё нет
	// на сервере.
	Day  string              `json:"day,omitempty"`
	On   time.Duration       `json:"on,omitempty"`
	Past []protocol.PowerDay `json:"past,omitempty"`
}

// resetHour: с какого часа считается день компьютера. Он общий для всех, поэтому
// берётся у первого пользователя под контролем.
func (k *Keeper) resetHour() int {
	first, hour := "", defaultReset
	for sid, u := range k.data.Users {
		if u.Rules != nil && (first == "" || sid < first) {
			first, hour = sid, u.Rules.ResetHour
		}
	}
	return hour
}

// powerTick ведёт учёт работы компьютера и замечает, что его включали заново.
// kept: агент запущен заново, а пользователь всё это время не выходил из Windows,
// то есть останавливали Zontik, а не компьютер.
func (k *Keeper) powerTick(now time.Time, kept bool) {
	p := &k.data.Power
	gap := now.Sub(p.Seen)
	switch {
	case p.Seen.IsZero(): // первый запуск после установки или обновления
		p.Since, gap = now.UTC(), 0
	case kept && gap >= 0:
	case gap < 0 || gap > powerGap:
		if gap > 0 {
			k.event(p.Seen, "Компьютер выключен или уснул, работал "+pause(p.Seen.Sub(p.Since)))
		}
		k.event(now, "Компьютер включён")
		p.Since, gap = now.UTC(), 0
	}
	// Назад день не сдвигается, как и у пользователей.
	if day := rules.DayKey(now, k.resetHour()); day > p.Day {
		if p.Day != "" && p.On >= time.Second {
			p.Past = append(p.Past, protocol.PowerDay{Day: p.Day, Seconds: int64(p.On / time.Second), Final: true})
			p.Past = p.Past[max(0, len(p.Past)-maxPast):]
		}
		p.Day, p.On = day, 0
	}
	p.On += gap
	p.Seen = now.UTC()
}

// Power описывает работу компьютера для сервера.
func (k *Keeper) Power() protocol.PowerReport {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.data.Power
	r := protocol.PowerReport{Days: slices.Clone(p.Past[:min(len(p.Past), daysPerSync)])}
	if !p.Since.IsZero() {
		r.Since = p.Since.Unix()
	}
	if p.Day != "" {
		r.Days = append(r.Days, protocol.PowerDay{Day: p.Day, Seconds: int64(p.On / time.Second)})
	}
	return r
}

// roll начинает новый день. Программы сбрасываются вместе с общим временем, а
// итоги прошедшего дня ждут отправки на сервер.
func (u *user) roll(now time.Time) {
	prev := u.day()
	u.Usage.Roll(*u.Rules, now)
	if u.Usage.Day == prev.Day {
		return
	}
	if prev.Day != "" && prev.ActiveSeconds+prev.ExtraSeconds+prev.IdleSeconds > 0 {
		u.Past = append(u.Past, prev)
		u.Past = u.Past[max(0, len(u.Past)-maxPast):]
	}
	u.Idle = 0
	for _, a := range u.Apps {
		a.Usage = rules.AppUsage{}
	}
}

// day описывает текущий день для журнала.
func (u *user) day() protocol.DayReport {
	d := protocol.DayReport{
		Day:           u.Usage.Day,
		ActiveSeconds: int64(u.Usage.Active / time.Second),
		ExtraSeconds:  int64(u.Usage.Extra / time.Second),
		IdleSeconds:   int64(u.Idle / time.Second),
	}
	for _, a := range u.Apps {
		if s := a.used(); s > 0 {
			d.Apps = append(d.Apps, protocol.DayApp{Path: a.Path, Name: a.Name, Seconds: s})
		}
	}
	sort.Slice(d.Apps, func(i, j int) bool { return d.Apps[i].Path < d.Apps[j].Path })
	return d
}

// Days возвращает завершённые дни, о которых сервер ещё не знает, и текущий.
func (k *Keeper) Days(now time.Time) []protocol.DayReport {
	k.mu.Lock()
	defer k.mu.Unlock()
	var past, today []protocol.DayReport
	for sid, u := range k.data.Users {
		if u.Rules != nil {
			u.roll(now)
			d := u.day()
			d.SID = sid
			today = append(today, d)
		}
		for _, d := range u.Past {
			d.SID, d.Final = sid, true
			past = append(past, d)
		}
	}
	sort.Slice(past, func(i, j int) bool {
		return past[i].Day < past[j].Day || past[i].Day == past[j].Day && past[i].SID < past[j].SID
	})
	return append(past[:min(len(past), daysPerSync)], today...)
}

// watch замечает вход и выход. Сеанс узнаётся по времени входа в Windows, поэтому
// перезапуск агента входом не считается, а выключенный компьютер считается выходом.
func (k *Keeper) watch(now time.Time, here map[string]session.Session) {
	for sid, u := range k.data.Users {
		s, ok := here[sid]
		if ok {
			u.missing = time.Time{}
			if other := u.Logon != 0 && s.Logon != 0 && u.Logon != s.Logon; !u.In || other {
				if u.In {
					k.left(u)
				}
				if u.In = true; u.Rules != nil {
					k.event(now, u.Name+": вход в Windows")
				}
			}
			u.Logon, u.InAt = s.Logon, now.UTC()
			continue
		}
		if !u.In {
			continue
		}
		if u.missing.IsZero() {
			u.missing = now
		}
		if now.Sub(u.missing) >= gone {
			k.left(u)
		}
	}
}

func (k *Keeper) left(u *user) {
	if u.In = false; u.Rules != nil {
		k.event(u.InAt, u.Name+": выход из Windows или смена пользователя")
	}
}

// restarted проверяет, почему агент начал работу заново. Если пользователь всё это
// время не выходил из Windows, компьютер не выключали: остановили сам Zontik.
// Тогда возвращает true.
func (k *Keeper) restarted(now time.Time, here map[string]session.Session) bool {
	kept := false
	for sid, u := range k.data.Users {
		s, ok := here[sid]
		if !u.In || !ok || s.Logon == 0 || s.Logon != u.Logon {
			continue
		}
		if kept = true; u.Rules == nil {
			continue
		}
		switch {
		case k.data.Host != 0 && k.data.Host != k.host:
			k.event(now, "Служба Zontik была остановлена и снова запущена, перерыв "+pause(now.Sub(u.InAt)))
		case k.data.Running:
			k.event(now, "Агент Zontik был закрыт или упал и снова запущен, перерыв "+pause(now.Sub(u.InAt)))
		}
		return true
	}
	return kept
}

func pause(d time.Duration) string {
	if d < time.Minute {
		return "меньше минуты"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	return strings.TrimSuffix(strings.TrimPrefix(fmt.Sprintf("%d ч %d мин", h, m), "0 ч "), " 0 мин")
}
