// Package rules считает время за компьютером и решает, можно ли им пользоваться.
// Здесь нет ни Windows, ни сети, ни часов: текущее время всегда передают снаружи.
package rules

import (
	"errors"
	"time"
)

const (
	// Unlimited: ограничений впереди нет.
	Unlimited time.Duration = -1

	MaxExtension = 12 * 60 // минут за один раз
	dayMinutes   = 24 * 60
)

// Settings задаёт родитель. Нулевое значение ничего не ограничивает.
type Settings struct {
	// LimitMinutes: дневной лимит, 0 означает «без лимита».
	LimitMinutes int `json:"limit_minutes"`
	// From и To: разрешённые часы в минутах от полуночи. Если равны, часы не
	// ограничены. Если From больше To, интервал переходит через полночь.
	From int `json:"from"`
	To   int `json:"to"`
	// ResetHour: час, в который начинается новый день.
	ResetHour int `json:"reset_hour"`
}

func (s Settings) Validate() error {
	switch {
	case s.LimitMinutes < 0 || s.LimitMinutes > dayMinutes:
		return errors.New("лимит должен быть от 0 до 1440 минут")
	case s.From < 0 || s.From >= dayMinutes || s.To < 0 || s.To >= dayMinutes:
		return errors.New("некорректные разрешённые часы")
	case s.ResetHour < 0 || s.ResetHour > 23:
		return errors.New("час сброса должен быть от 0 до 23")
	}
	return nil
}

// Usage: сколько потрачено за текущий день.
type Usage struct {
	Day string `json:"day"`
	// Active расходует лимит, Extra потрачено во время продления и лимит не трогает.
	Active time.Duration `json:"active"`
	Extra  time.Duration `json:"extra"`
	// WindowEnd: конец разового продления, UTC.
	WindowEnd time.Time `json:"window_end,omitzero"`
	// Locked: родитель закрыл компьютер сам. Новый день это не отменяет.
	Locked bool `json:"locked,omitempty"`
}

type State string

const (
	Allowed  State = "allowed"
	Extended State = "extended"
	Limit    State = "limit"  // дневной лимит исчерпан
	Hours    State = "hours"  // запрещённое время
	Locked   State = "locked" // закрыл родитель
)

// StateNames: состояния компьютера словами, для панели и журнала.
var StateNames = map[State]string{
	Allowed:  "можно пользоваться",
	Extended: "действует продление",
	Limit:    "дневной лимит исчерпан",
	Hours:    "сейчас запрещённое время",
	Locked:   "закрыт из панели",
}

func (s State) Blocked() bool { return s == Limit || s == Hours || s == Banned || s == Locked }

type Status struct {
	State State
	// Remaining: сколько осталось до блокировки, если не отходить от компьютера.
	Remaining time.Duration
}

func (s Settings) limit() time.Duration { return time.Duration(s.LimitMinutes) * time.Minute }

func (s Settings) hoursOpen(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	switch {
	case s.From == s.To:
		return true
	case s.From < s.To:
		return m >= s.From && m < s.To
	default:
		return m >= s.From || m < s.To
	}
}

// day возвращает начало «дня» с учётом часа сброса.
func (s Settings) day(t time.Time) time.Time {
	y, m, d := t.Date()
	if t.Hour() < s.ResetHour {
		d--
	}
	return time.Date(y, m, d, s.ResetHour, 0, 0, 0, t.Location())
}

// DayKey: дата «дня», который начинается в час reset. Ночь до этого часа
// относится к прошедшему дню.
func DayKey(t time.Time, reset int) string {
	return Settings{ResetHour: reset}.day(t).Format(time.DateOnly)
}

func (s Settings) nextReset(t time.Time) time.Time {
	y, m, d := s.day(t).Date()
	return time.Date(y, m, d+1, s.ResetHour, 0, 0, 0, t.Location())
}

func (s Settings) nextClose(t time.Time) time.Time {
	y, m, d := t.Date()
	c := time.Date(y, m, d, 0, s.To, 0, 0, t.Location())
	if !c.After(t) {
		c = time.Date(y, m, d+1, 0, s.To, 0, 0, t.Location())
	}
	return c
}

func (s Settings) nextOpen(t time.Time) time.Time {
	y, m, d := t.Date()
	o := time.Date(y, m, d, 0, s.From, 0, 0, t.Location())
	if !o.After(t) {
		o = time.Date(y, m, d+1, 0, s.From, 0, 0, t.Location())
	}
	return o
}

// Opens говорит, когда заблокированный компьютер откроется сам. Нулевое время:
// сам не откроется, его закрыл родитель.
func (u *Usage) Opens(s Settings, now time.Time) time.Time {
	if u.Locked {
		return time.Time{}
	}
	t := now
	if s.LimitMinutes > 0 && u.Active >= s.limit() {
		t = s.nextReset(now)
	}
	if !s.hoursOpen(t) {
		t = s.nextOpen(t)
	}
	return t
}

// Warn решает, пора ли предупредить о скорой блокировке. prev: остаток при
// прошлой проверке; если её не было, передают Unlimited.
func Warn(prev, left time.Duration) bool {
	if left <= 0 { // уже закрыто или ограничений нет
		return false
	}
	for _, t := range []time.Duration{10 * time.Minute, 5 * time.Minute} {
		if left <= t && (prev > t || prev == Unlimited) {
			return true
		}
	}
	return false
}

// Roll начинает новый день, когда пора. Назад день не сдвигается: иначе смена
// часа сброса или перевод часов обнуляли бы счётчик.
func (u *Usage) Roll(s Settings, now time.Time) {
	if key := s.day(now).Format(time.DateOnly); key > u.Day {
		*u = Usage{Day: key, Locked: u.Locked}
	}
}

// Spend записывает время, проведённое за компьютером. Пока компьютер должен быть
// заблокирован, время не идёт.
func (u *Usage) Spend(s Settings, now time.Time, step time.Duration) {
	switch u.Status(s, now).State {
	case Extended:
		u.Extra += step
	case Allowed:
		u.Active += step
	}
}

// Lock закрывает компьютер, пока родитель его не откроет. Действующее продление
// отменяется, а новое открывает компьютер на своё время.
func (u *Usage) Lock(locked bool) {
	if u.Locked = locked; locked {
		u.WindowEnd = time.Time{}
	}
}

// Extend даёт разовое окно. Следующее продление добавляется к концу текущего.
// Окно не переходит в новый день.
func (u *Usage) Extend(s Settings, now time.Time, minutes int) error {
	if minutes < 1 || minutes > MaxExtension {
		return errors.New("продлить можно на время от 1 минуты до 12 часов")
	}
	u.Roll(s, now)
	start := now
	if u.WindowEnd.After(now) {
		start = u.WindowEnd
	}
	end := start.Add(time.Duration(minutes) * time.Minute)
	if reset := s.nextReset(now); end.After(reset) {
		end = reset
	}
	u.WindowEnd = end.UTC()
	return nil
}

// Status вызывают после Roll.
func (u *Usage) Status(s Settings, now time.Time) Status {
	left := s.limit() - u.Active
	if u.WindowEnd.After(now) {
		end := u.WindowEnd.In(now.Location())
		if u.Locked {
			return Status{Extended, end.Sub(now)}
		}
		if !end.Before(s.nextReset(now)) {
			left = s.limit()
		}
		rest := s.span(end, left, 1)
		if rest != Unlimited {
			rest += end.Sub(now)
		}
		return Status{Extended, rest}
	}
	switch {
	case u.Locked:
		return Status{State: Locked}
	case !s.hoursOpen(now):
		return Status{State: Hours}
	case s.LimitMinutes > 0 && left <= 0:
		return Status{State: Limit}
	}
	return Status{Allowed, s.span(now, left, 1)}
}

// span считает, сколько можно работать с момента t без перерыва. На сбросе лимит
// обновляется, поэтому расчёт заглядывает на days дней вперёд.
func (s Settings) span(t time.Time, left time.Duration, days int) time.Duration {
	limited, hours := s.LimitMinutes > 0, s.From != s.To
	if !limited && !hours {
		return Unlimited
	}
	if !s.hoursOpen(t) || (limited && left <= 0) {
		return 0
	}
	toReset := s.nextReset(t).Sub(t)
	end := time.Duration(1<<63 - 1)
	if limited {
		end = left
	}
	if hours {
		end = min(end, s.nextClose(t).Sub(t))
	}
	if end < toReset {
		return end
	}
	if days == 0 {
		return toReset
	}
	return toReset + s.span(t.Add(toReset), s.limit(), days-1)
}
