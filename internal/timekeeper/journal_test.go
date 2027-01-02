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
	f.Delivered(sent, nil, nil, f.now)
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
	f.wantNews("12:05:10 Компьютер выключен или уснул, работал 5 мин", "13:05:11 Компьютер включён",
		"12:05:10 Петя: выход из Windows или смена пользователя", "13:05:11 Петя: вход в Windows")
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

	f.Delivered(nil, days, nil, f.now)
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
		f.Delivered(nil, days, nil, f.now)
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

func TestPower(t *testing.T) {
	f := setup(t, 0)
	s := session.Session{SID: petya, Name: "Петя", Logon: 100}
	f.run(10*time.Minute, s)
	f.news()
	p := f.Power()
	if p.Since != noon.Add(time.Second).Unix() || len(p.Days) != 1 || p.Days[0].Day != "2026-12-29" || p.Days[0].Seconds != 599 || p.Days[0].Final {
		t.Fatalf("работа компьютера: %+v", p)
	}

	// Агент обновился: компьютер при этом не выключали.
	f.data.Running = false
	f.save(f.now)
	f.reopen()
	f.now = f.now.Add(20 * time.Second)
	f.run(time.Minute, s)
	if p := f.Power(); p.Since != noon.Add(time.Second).Unix() || p.Days[0].Seconds != 679 {
		t.Errorf("после перезапуска агента: %+v", p)
	}
	f.wantNews()

	// Сон: замеров не было час.
	f.now = f.now.Add(time.Hour)
	f.run(time.Minute, s)
	f.wantNews("12:11:20 Компьютер выключен или уснул, работал 11 мин", "13:11:21 Компьютер включён")
	if p := f.Power(); p.Since != f.now.Add(-59*time.Second).Unix() || p.Days[0].Seconds != 738 {
		t.Errorf("после сна: %+v", p)
	}

	// Службу останавливали на час, ребёнок из Windows не выходил: компьютер работал.
	f.data.Running = false
	f.save(f.now)
	f.reopen()
	f.host++
	since := f.Power().Since
	f.now = f.now.Add(time.Hour)
	f.run(time.Second, s)
	f.wantNews("14:12:21 Служба Zontik была остановлена и снова запущена, перерыв 1 ч")
	if p := f.Power(); p.Since != since || p.Days[0].Seconds != 738+3601 {
		t.Errorf("после остановки службы: %+v", p)
	}

	// Новый день: прошлый ждёт отправки, пока сервер его не примет.
	f.now = f.now.Add(24 * time.Hour)
	f.run(30*time.Second, s)
	f.save(f.now)
	f.reopen()
	p = f.Power()
	if len(p.Days) != 2 || !p.Days[0].Final || p.Days[0].Day != "2026-12-29" || p.Days[1].Day != "2026-12-30" || p.Days[1].Seconds != 29 {
		t.Fatalf("дни: %+v", p.Days)
	}
	f.Delivered(nil, nil, p.Days, f.now)
	if p := f.Power(); len(p.Days) != 1 || p.Days[0].Final {
		t.Errorf("после доставки: %+v", p.Days)
	}
}
