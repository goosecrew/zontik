package rules

import (
	"testing"
	"time"
)

var zone = time.FixedZone("MSK", 3*3600)

func at(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, zone) }

func use(day string, minutes int) Usage {
	return Usage{Day: day, Active: time.Duration(minutes) * time.Minute}
}

func TestStatus(t *testing.T) {
	evening := Settings{LimitMinutes: 120, From: 8 * 60, To: 21 * 60, ResetHour: 4}
	night := Settings{From: 22 * 60, To: 6 * 60, ResetHour: 4}
	for name, c := range map[string]struct {
		s    Settings
		u    Usage
		now  time.Time
		want Status
	}{
		"без ограничений":                  {Settings{}, use("2026-12-29", 600), at(29, 12, 0), Status{Allowed, Unlimited}},
		"лимит раньше закрытия":            {evening, use("2026-12-29", 30), at(29, 12, 0), Status{Allowed, 90 * time.Minute}},
		"закрытие раньше лимита":           {evening, use("2026-12-29", 0), at(29, 20, 15), Status{Allowed, 45 * time.Minute}},
		"лимит исчерпан":                   {evening, use("2026-12-29", 120), at(29, 12, 0), Status{Limit, 0}},
		"поздно":                           {evening, use("2026-12-29", 0), at(29, 21, 0), Status{Hours, 0}},
		"рано":                             {evening, use("2026-12-29", 0), at(29, 7, 59), Status{Hours, 0}},
		"ровно открылось":                  {evening, use("2026-12-29", 0), at(29, 8, 0), Status{Allowed, 2 * time.Hour}},
		"часы через полночь, вечер":        {night, use("2026-12-29", 0), at(29, 23, 0), Status{Allowed, 7 * time.Hour}},
		"часы через полночь, утро":         {night, use("2026-12-29", 0), at(30, 5, 0), Status{Allowed, time.Hour}},
		"часы через полночь, день":         {night, use("2026-12-29", 0), at(29, 12, 0), Status{Hours, 0}},
		"сброс даёт новый лимит":           {Settings{LimitMinutes: 60, ResetHour: 4}, use("2026-12-28", 10), at(29, 3, 50), Status{Allowed, 70 * time.Minute}},
		"продление после лимита":           {evening, Usage{Day: "2026-12-29", Active: 2 * time.Hour, WindowEnd: at(29, 12, 30)}, at(29, 12, 0), Status{Extended, 30 * time.Minute}},
		"продление не тратит остаток":      {evening, Usage{Day: "2026-12-29", Active: time.Hour, WindowEnd: at(29, 12, 30)}, at(29, 12, 0), Status{Extended, 90 * time.Minute}},
		"продление вне часов":              {evening, Usage{Day: "2026-12-29", WindowEnd: at(29, 22, 0)}, at(29, 21, 30), Status{Extended, 30 * time.Minute}},
		"продление кончилось":              {evening, Usage{Day: "2026-12-29", WindowEnd: at(29, 22, 0)}, at(29, 22, 0), Status{Hours, 0}},
		"продление без других ограничений": {Settings{}, Usage{Day: "2026-12-29", WindowEnd: at(29, 13, 0)}, at(29, 12, 0), Status{Extended, Unlimited}},
	} {
		if got := c.u.Status(c.s, c.now); got != c.want {
			t.Errorf("%s: получили %+v, ждали %+v", name, got, c.want)
		}
	}
}

func TestDayRollsAtResetHour(t *testing.T) {
	s := Settings{LimitMinutes: 60, ResetHour: 4}
	u := use("2026-12-28", 60)
	u.Roll(s, at(29, 3, 59))
	if u.Active != time.Hour {
		t.Error("день сменился раньше сброса")
	}
	u.WindowEnd = at(29, 5, 0)
	u.Roll(s, at(29, 4, 0))
	if u != (Usage{Day: "2026-12-29"}) {
		t.Errorf("после сброса: %+v", u)
	}
}

func TestDayNeverGoesBack(t *testing.T) {
	u := use("2026-12-29", 60)
	u.Roll(Settings{ResetHour: 23}, at(29, 12, 0)) // родитель передвинул сброс на вечер
	u.Roll(Settings{ResetHour: 4}, at(20, 12, 0))  // часы перевели назад
	if u.Active != time.Hour {
		t.Errorf("счётчик обнулился: %+v", u)
	}
}

func TestExtend(t *testing.T) {
	s := Settings{LimitMinutes: 60, From: 8 * 60, To: 21 * 60, ResetHour: 4}
	u := use("2026-12-29", 60)
	for _, want := range []time.Time{at(29, 22, 0), at(29, 22, 30)} {
		if err := u.Extend(s, at(29, 21, 30), 30); err != nil || !u.WindowEnd.Equal(want) {
			t.Fatalf("окно до %v, %v; ждали %v", u.WindowEnd, err, want)
		}
	}
	if u.Active != time.Hour {
		t.Error("продление изменило дневной счётчик")
	}
	// Истёкшее окно не продолжается задним числом.
	if u.Extend(s, at(29, 23, 0), 15); !u.WindowEnd.Equal(at(29, 23, 15)) {
		t.Errorf("новое окно до %v", u.WindowEnd)
	}
	if u.Extend(s, at(30, 3, 50), 30); !u.WindowEnd.Equal(at(30, 4, 0)) {
		t.Errorf("окно перешло через сброс: %v", u.WindowEnd)
	}
	for _, m := range []int{0, -5, MaxExtension + 1} {
		if u.Extend(s, at(29, 12, 0), m) == nil {
			t.Errorf("принято продление на %d минут", m)
		}
	}
}

func TestSpend(t *testing.T) {
	s := Settings{LimitMinutes: 60, ResetHour: 4}
	u := use("2026-12-29", 59)
	for range 200 {
		u.Spend(s, at(29, 12, 0), time.Second)
	}
	if u.Active != time.Hour {
		t.Errorf("после лимита время продолжило идти: %v", u.Active)
	}
	u.Extend(s, at(29, 12, 0), 30)
	u.Spend(s, at(29, 12, 1), time.Second)
	if u.Active != time.Hour || u.Extra != time.Second {
		t.Errorf("во время продления: %+v", u)
	}
}

func TestValidate(t *testing.T) {
	for _, s := range []Settings{{LimitMinutes: -1}, {LimitMinutes: 1441}, {From: 1440}, {To: -1}, {ResetHour: 24}} {
		if s.Validate() == nil {
			t.Errorf("приняты настройки %+v", s)
		}
	}
	if err := (Settings{120, 480, 1260, 4}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestOpens(t *testing.T) {
	s := Settings{LimitMinutes: 60, From: 8 * 60, To: 21 * 60, ResetHour: 4}
	noHours := Settings{LimitMinutes: 60, ResetHour: 4}
	for name, c := range map[string]struct {
		s         Settings
		used      int
		now, want time.Time
	}{
		"лимит вышел днём":          {s, 60, at(29, 15, 0), at(30, 8, 0)},
		"лимит вышел, часов нет":    {noHours, 60, at(29, 15, 0), at(30, 4, 0)},
		"поздний вечер":             {s, 10, at(29, 22, 0), at(30, 8, 0)},
		"раннее утро":               {s, 0, at(29, 6, 0), at(29, 8, 0)},
		"ночь до сброса, лимит был": {s, 60, at(29, 2, 0), at(29, 8, 0)},
	} {
		u := use("2026-12-29", c.used)
		if got := u.Opens(c.s, c.now); !got.Equal(c.want) {
			t.Errorf("%s: %v, ждали %v", name, got, c.want)
		}
	}
}

func TestWarn(t *testing.T) {
	const m = time.Minute
	for _, c := range []struct {
		prev, left time.Duration
		want       bool
	}{
		{10*m + 1, 10 * m, true}, {10 * m, 10*m - 1, false}, {5*m + 1, 5 * m, true}, {5 * m, 4 * m, false},
		{20 * m, 3 * m, true}, {Unlimited, 7 * m, true}, {Unlimited, 20 * m, false}, {20 * m, Unlimited, false},
		{m, 0, false}, {0, 5 * m, false}, {0, 30 * m, false},
	} {
		if got := Warn(c.prev, c.left); got != c.want {
			t.Errorf("было %v, стало %v: %v", c.prev, c.left, got)
		}
	}
}
