package desktop

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
	"github.com/goosecrew/zontik/internal/testdir"
	"github.com/goosecrew/zontik/internal/timekeeper"
)

const petya, code = "S-1-5-21-1", "246810"

func keeperFor(t *testing.T, sid string, set rules.Settings) *timekeeper.Keeper {
	t.Helper()
	k := timekeeper.Open(filepath.Join(testdir.New(t), "time.json"), slog.New(slog.DiscardHandler))
	if err := k.SetRules([]protocol.UserRules{{SID: sid, Settings: set}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	h, _ := bcrypt.GenerateFromPassword([]byte(code), bcrypt.MinCost)
	if err := k.SetCode(string(h), time.Now()); err != nil {
		t.Fatal(err)
	}
	return k
}

// closedNow: правила, по которым сейчас запрещённое время.
func closedNow() rules.Settings {
	m := time.Now().Hour()*60 + time.Now().Minute()
	return rules.Settings{From: (m + 120) % 1440, To: (m + 180) % 1440, ResetHour: (time.Now().Hour() + 12) % 24}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("не дождались: %s", what)
}

// fake играет роль окон.
type fake struct {
	net.Conn
	in *bufio.Scanner
}

func (f *fake) next(t *testing.T) (m message) {
	t.Helper()
	f.SetReadDeadline(time.Now().Add(5 * time.Second))
	if !f.in.Scan() {
		t.Fatalf("канал закрыт: %v", f.in.Err())
	}
	if err := json.Unmarshal(f.in.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *fake) say(t *testing.T, r request) {
	t.Helper()
	b, _ := json.Marshal(r)
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func fakes() (Launcher, chan *fake) {
	opened := make(chan *fake, 10)
	return func(session.Session) (io.ReadWriteCloser, error) {
		a, b := net.Pipe()
		opened <- &fake{b, bufio.NewScanner(b)}
		return a, nil
	}, opened
}

func (m *Manager) ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sc := range m.screens {
		if sc.out != nil {
			return true
		}
	}
	return false
}

func TestScreenLifecycle(t *testing.T) {
	launch, opened := fakes()
	k := keeperFor(t, petya, closedNow())
	m := New(k, slog.New(slog.DiscardHandler), launch)
	child := []session.Session{{ID: 1, SID: petya, Name: "Петя"}, {ID: 2, SID: "S-1-5-21-2", Name: "Папа"}}
	k.Tick(time.Now(), child)

	m.Update(time.Now(), child)
	ui := <-opened
	eventually(t, "запуск", m.ready)
	m.Update(time.Now(), child)
	if s := ui.next(t); s.State != rules.Hours || !s.HasCode || s.Opens == "" {
		t.Fatalf("состояние: %+v", s)
	}
	if len(opened) != 0 {
		t.Error("окна открыты пользователю без контроля")
	}

	ui.say(t, request{Type: "code", Code: "000000", Grant: rules.Grant{Minutes: 30}})
	if r := ui.next(t); r.Type != "result" || r.OK || !strings.Contains(r.Error, "4") {
		t.Errorf("неверный код: %+v", r)
	}
	ui.say(t, request{Type: "code", Code: code, Grant: rules.Grant{Minutes: 30}})
	if r := ui.next(t); !r.OK {
		t.Errorf("верный код: %+v", r)
	}
	m.Update(time.Now(), child)
	if s := ui.next(t); s.State != rules.Extended || s.Remaining < 1790 {
		t.Errorf("после кода: %+v", s)
	}

	// Простой из окон останавливает учёт, но только пока данные свежие.
	ui.say(t, request{Type: "idle", Seconds: 301})
	idle := func(now time.Time) bool {
		list := []session.Session{child[0]}
		m.markIdle(list, now)
		return list[0].Idle
	}
	eventually(t, "простой", func() bool { return idle(time.Now()) })
	if idle(time.Now().Add(idleFresh)) {
		t.Error("поверили старым данным о простое")
	}

	// Закрытые окна открываются снова, и это видно в журнале.
	ui.Close()
	eventually(t, "закрытие", func() bool { return !m.ready() })
	m.Update(time.Now().Add(maxBackoff), child)
	ui = <-opened
	eventually(t, "перезапуск", m.ready)
	if e := k.Events(); !strings.Contains(e[len(e)-1].Text, "запущены снова") {
		t.Errorf("журнал: %+v", e)
	}

	k.SetRules([]protocol.UserRules{}, time.Now())
	m.Update(time.Now(), child)
	if ui.SetReadDeadline(time.Now().Add(5 * time.Second)); ui.in.Scan() {
		t.Error("окна остались после снятия контроля")
	}
}

func TestWarnOnce(t *testing.T) {
	launch, opened := fakes()
	k := keeperFor(t, petya, rules.Settings{LimitMinutes: 8, ResetHour: (time.Now().Hour() + 12) % 24})
	m := New(k, slog.New(slog.DiscardHandler), launch)
	child := []session.Session{{ID: 1, SID: petya, Name: "Петя"}}
	m.Update(time.Now(), child)
	ui := <-opened
	eventually(t, "запуск", m.ready)
	m.Update(time.Now(), child)
	m.Update(time.Now(), child)
	var got []string
	for range 3 {
		got = append(got, ui.next(t).Type)
	}
	if s := strings.Join(got, " "); s != "state warn state" {
		t.Errorf("сообщения: %s", s)
	}
	m.Close()
}

func TestHungScreenIsClosed(t *testing.T) {
	launch, opened := fakes()
	m := New(keeperFor(t, petya, closedNow()), slog.New(slog.DiscardHandler), launch)
	child := []session.Session{{ID: 1, SID: petya, Name: "Петя"}}
	m.Update(time.Now(), child)
	<-opened // никто не читает
	eventually(t, "запуск", m.ready)
	for range 30 {
		m.Update(time.Now(), child)
	}
	eventually(t, "закрытие зависших окон", func() bool { return !m.ready() })
}

func TestLaunchFailureIsReportedOnce(t *testing.T) {
	k := keeperFor(t, petya, closedNow())
	tries := make(chan struct{}, 20)
	m := New(k, slog.New(slog.DiscardHandler), func(session.Session) (io.ReadWriteCloser, error) {
		tries <- struct{}{}
		return nil, errors.New("нельзя")
	})
	child := []session.Session{{ID: 1, SID: petya, Name: "Петя"}}
	for i := range 6 {
		now := time.Now().Add(time.Duration(i+1) * maxBackoff * 2)
		m.Update(now, child)
		<-tries
		eventually(t, "неудача", func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			return !m.screens[1].launching
		})
	}
	if e := k.Events(); len(e) != 1 || !strings.Contains(e[0].Text, "не удалось") {
		t.Errorf("журнал: %+v", e)
	}
}

func TestAppLimitOnScreen(t *testing.T) {
	const game = `C:\Games\Game.exe`
	launch, opened := fakes()
	k := keeperFor(t, petya, rules.Settings{})
	set := func(a rules.App) {
		a.Path, a.Name = strings.ToLower(game), "Игра"
		r := protocol.UserRules{SID: petya, Settings: rules.Settings{ResetHour: (time.Now().Hour() + 12) % 24}, Apps: []rules.App{a}}
		if err := k.SetRules([]protocol.UserRules{r}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	set(rules.App{Banned: true})
	m := New(k, slog.New(slog.DiscardHandler), launch)
	child := []session.Session{{ID: 1, SID: petya, Name: "Петя"}}
	m.Update(time.Now(), child)
	ui := <-opened
	eventually(t, "запуск", m.ready)

	// Запрещённая программа закрывается сразу, не дожидаясь следующей секунды.
	ui.say(t, request{Type: "idle", App: game, Name: "Game"})
	if b := ui.next(t); b.Type != "block" || b.App != game || b.Name != "Игра" || b.State != rules.Banned || b.Opens != "" || !b.HasCode {
		t.Fatalf("запрет: %+v", b)
	}
	m.markIdle(child, time.Now())
	if child[0].App != game || child[0].AppName != "Game" {
		t.Errorf("сеанс: %+v", child[0])
	}
	k.Tick(time.Now(), child)
	m.Update(time.Now(), child)
	if s := ui.next(t); s.State != rules.Allowed || len(s.Hide) != 1 || s.Hide[0] != game || len(s.Apps) != 1 || !s.Apps[0].Limit {
		t.Errorf("состояние: %+v", s)
	}
	if b := ui.next(t); b.Type != "block" {
		t.Errorf("запрет не повторён: %+v", b)
	}

	ui.say(t, request{Type: "code", Code: code, App: game, Grant: rules.Grant{Minutes: 4}})
	if r := ui.next(t); !r.OK {
		t.Fatalf("код: %+v", r)
	}
	for i, want := range []string{"state", "app_warn", "state", "state"} {
		if i != 1 {
			m.Update(time.Now(), child)
		}
		if got := ui.next(t); got.Type != want || len(got.Hide) != 0 || (want == "app_warn" && (got.Minutes != 4 || got.Name != "Игра")) {
			t.Errorf("после кода, %d: %+v", i, got)
		}
	}

	// Старым данным об активной программе не верим.
	set(rules.App{LimitMinutes: 1})
	later := time.Now().Add(idleFresh)
	old := []session.Session{{ID: 1, SID: petya}}
	m.markIdle(old, later)
	if old[0].App != "" {
		t.Error("поверили старым данным о программе")
	}
	m.Close()
}
