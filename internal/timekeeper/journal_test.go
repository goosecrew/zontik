package timekeeper

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
)

// news забирает новые события, как это делает сервер.
func (f *fixture) news() []string {
	var out []string
	sent := f.Events()
	for _, e := range sent {
		out = append(out, time.Unix(e.Time, 0).Format("15:04:05 ")+e.Text)
	}
	f.Delivered(sent, nil, f.now)
	return out
}

func (f *fixture) wantNews(want ...string) {
	f.t.Helper()
	if got := f.news(); !slices.Equal(got, want) {
		f.t.Errorf("события %q, ожидались %q", got, want)
	}
}

func TestSignInAndOut(t *testing.T) {
	f := setup(t, 0)
	s := session.Session{SID: petya, Name: "Петя", Logon: 100}
	f.run(time.Minute, s, session.Session{SID: parent, Name: "Мама", Logon: 1})
	f.wantNews("12:00:01 Петя: вход в Windows")

	f.run(10 * time.Second) // Windows ненадолго не ответила
	f.run(time.Minute, s)
	f.wantNews()

	f.run(time.Minute)
	f.wantNews("12:02:10 Петя: выход из Windows или смена пользователя")
	f.run(time.Minute, s)
	f.wantNews("12:03:11 Петя: вход в Windows")

	// Перезапуск ради обновления: тот же вход и та же служба.
	f.data.Running = false
	f.save(f.now)
	f.reopen()
	f.run(time.Minute, s)
	f.wantNews()

	// Компьютер выключали: вход другой, прошлый закончился, когда его видели.
	f.save(f.now)
	f.reopen()
	f.now = f.now.Add(time.Hour)
	s.Logon = 200
	f.run(time.Second, s)
	f.wantNews("12:05:10 Петя: выход из Windows или смена пользователя", "13:05:11 Петя: вход в Windows")
}

func TestStoppingZontikIsNoticed(t *testing.T) {
	f := setup(t, 0)
	s := session.Session{SID: petya, Name: "Петя", Logon: 100}
	f.run(time.Minute, s)
	f.news()

	f.reopen() // агент убит: отметка о работе осталась на диске
	f.run(time.Second, s)
	f.wantNews("12:01:01 Агент Zontik был закрыт или упал и снова запущен, перерыв меньше минуты")

	f.data.Running = false
	f.save(f.now)
	f.reopen()
	f.host++
	f.now = f.now.Add(65 * time.Minute)
	f.run(time.Second, s)
	f.wantNews("13:06:02 Служба Zontik была остановлена и снова запущена, перерыв 1 ч 5 мин")
}

func TestStateChangesAreLogged(t *testing.T) {
	f := setup(t, 1)
	s := session.Session{SID: petya, Name: "Петя", Logon: 100}
	f.run(2*time.Minute, s)
	f.wantNews("12:00:01 Петя: вход в Windows", "12:01:01 Петя: дневной лимит исчерпан")
}

func TestDaysAreKeptUntilDelivered(t *testing.T) {
	f := setup(t, 2)
	game := `C:\Games\game.exe`
	at := in(game)
	idle := session.Session{SID: petya, Idle: true}
	locked := session.Session{SID: petya, Locked: true}
	f.run(61*time.Second, at)
	f.run(time.Minute, idle)
	f.run(30*time.Second, locked)
	f.run(2*time.Minute, at)
	f.run(time.Hour, idle) // компьютер уже закрыт, это не простой

	today := f.Days(f.now)
	if len(today) != 1 || today[0].Final || today[0].Day != "2026-12-29" {
		t.Fatalf("сегодня: %+v", today)
	}
	for range 2 { // дважды сменился день, связи нет
		f.now = f.now.Add(24 * time.Hour)
		f.run(30*time.Second, at)
	}
	f.save(f.now)
	f.reopen()
	days := f.Days(f.now)
	if len(days) != 3 || !days[0].Final || !days[1].Final || days[2].Final {
		t.Fatalf("дни: %+v", days)
	}
	d := days[0]
	if d.SID != petya || d.Day != "2026-12-29" || d.ActiveSeconds != 120 || d.IdleSeconds != 90 {
		t.Errorf("первый день: %+v", d)
	}
	if len(d.Apps) != 1 || d.Apps[0].Path != game || d.Apps[0].Seconds != 120 {
		t.Errorf("программы первого дня: %+v", d.Apps)
	}
	if days[2].IdleSeconds != 0 || days[2].Day != "2026-12-31" {
		t.Errorf("новый день: %+v", days[2])
	}

	f.Delivered(nil, days, f.now)
	f.reopen()
	if left := f.Days(f.now); len(left) != 1 || left[0].Final || left[0].ActiveSeconds != 29 {
		t.Errorf("после доставки: %+v", left)
	}
}

func TestLongOfflineIsSentInParts(t *testing.T) {
	f := setup(t, 0)
	for range maxPast + 5 {
		f.run(5*time.Second, session.Session{SID: petya})
		f.now = f.now.Add(24 * time.Hour)
	}
	if n := len(f.data.Users[petya].Past); n > maxPast {
		t.Errorf("на диске %d дней", n)
	}
	total := 0
	for {
		days := f.Days(f.now)
		if len(days) > daysPerSync+1 {
			t.Fatalf("за раз %d дней", len(days))
		}
		if len(days) == 1 {
			break
		}
		total += len(days) - 1
		f.Delivered(nil, days, f.now)
	}
	if total != maxPast {
		t.Errorf("доставлено %d дней", total)
	}
}

func TestStateNamesCoverComputerStates(t *testing.T) {
	for _, s := range []rules.State{rules.Allowed, rules.Extended, rules.Limit, rules.Hours, rules.Locked} {
		if strings.TrimSpace(rules.StateNames[s]) == "" {
			t.Errorf("нет названия для %q", s)
		}
	}
}
