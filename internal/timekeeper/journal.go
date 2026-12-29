package timekeeper

import (
	"fmt"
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
)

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
func (k *Keeper) watch(now time.Time, sessions []session.Session) {
	here := map[string]session.Session{}
	for _, s := range sessions {
		if _, ok := here[s.SID]; !ok {
			here[s.SID] = s
		}
	}
	if !k.started {
		k.started = true
		k.restarted(now, here)
		k.data.Running, k.data.Host = true, k.host
		k.save(now)
	}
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
func (k *Keeper) restarted(now time.Time, here map[string]session.Session) {
	for sid, u := range k.data.Users {
		s, ok := here[sid]
		if u.Rules == nil || !u.In || !ok || s.Logon == 0 || s.Logon != u.Logon {
			continue
		}
		switch {
		case k.data.Host != 0 && k.data.Host != k.host:
			k.event(now, "Служба Zontik была остановлена и снова запущена, перерыв "+pause(now.Sub(u.InAt)))
		case k.data.Running:
			k.event(now, "Агент Zontik был закрыт или упал и снова запущен, перерыв "+pause(now.Sub(u.InAt)))
		}
		return
	}
}

func pause(d time.Duration) string {
	if d < time.Minute {
		return "меньше минуты"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	return strings.TrimSuffix(strings.TrimPrefix(fmt.Sprintf("%d ч %d мин", h, m), "0 ч "), " 0 мин")
}
