package timekeeper

import (
	"fmt"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
)

const game, editor = `C:\Games\Game.exe`, `C:\Windows\notepad.exe`

func (f *fixture) setApps(limit int, apps ...rules.App) {
	f.t.Helper()
	r := protocol.UserRules{SID: petya, Settings: rules.Settings{LimitMinutes: limit, ResetHour: 4}, Apps: apps}
	if err := f.SetRules([]protocol.UserRules{r}, f.now); err != nil {
		f.t.Fatal(err)
	}
}

func in(path string) session.Session {
	return session.Session{ID: 1, SID: petya, Name: "Петя", App: path, AppName: "Имя"}
}

func (f *fixture) app(path string) protocol.AppReport {
	f.t.Helper()
	for _, a := range f.report(petya).Apps {
		if rules.AppKey(a.Path) == rules.AppKey(path) {
			return a
		}
	}
	return protocol.AppReport{}
}

func TestAppTime(t *testing.T) {
	f := setup(t, 0)
	f.setApps(0, rules.App{Path: `c:\games\GAME.exe`, Name: "Игра", LimitMinutes: 30})
	f.Tick(f.now, nil)
	f.run(10*time.Minute, in(game))
	f.run(20*time.Minute, in(editor)) // игра в фоне времени не тратит
	idle := in(game)
	idle.Idle = true
	f.run(20*time.Minute, idle)
	if a := f.app(game); a.UsedSeconds != 600 || a.RemainingSeconds != 1200 || a.Name != "Игра" || a.State != rules.Allowed || a.Active {
		t.Errorf("игра: %+v", a)
	}
	if a := f.app(editor); a.UsedSeconds != 1200 || a.State != "" {
		t.Errorf("блокнот: %+v", a)
	}
	f.run(20*time.Minute, in(game))
	if a := f.app(game); a.State != rules.Grace || !a.Active {
		t.Errorf("лимит вышел: %+v", a)
	}
	f.run(5*time.Minute, in(game))
	f.reopen() // минуты на завершение не начинаются заново
	f.run(5*time.Minute, in(game))
	if a := f.app(game); a.State != rules.Limit {
		t.Errorf("после завершения: %+v", a)
	}
	if r := f.report(petya); r.State != rules.Allowed {
		t.Errorf("лимит программы закрыл компьютер: %+v", r)
	}

	f.now = time.Date(2026, 12, 30, 4, 0, 0, 0, time.Local)
	if a := f.app(game); a.State != rules.Allowed || a.UsedSeconds != 0 {
		t.Errorf("новый день: %+v", a)
	}
}

func TestAppExtensionDoesNotOpenComputer(t *testing.T) {
	f := setup(t, 0)
	f.setApps(10, rules.App{Path: game, Name: "Игра", Banned: true})
	f.Tick(f.now, nil)
	f.run(10*time.Minute, in(editor))
	if err := f.Extend(1, petya, game, rules.Grant{Minutes: 60}, f.now); err != nil {
		t.Fatal(err)
	}
	if a, r := f.app(game), f.report(petya); a.State != rules.Extended || r.State != rules.Limit {
		t.Errorf("игра %+v, компьютер %s", a, r.State)
	}
	f.run(time.Minute, in(game))
	if a := f.app(game); a.UsedSeconds != 0 {
		t.Errorf("при закрытом компьютере засчитано %d с", a.UsedSeconds)
	}
	// Та же команда второй раз времени не прибавляет.
	f.Extend(1, petya, game, rules.Grant{Minutes: 60}, f.now)
	if a := f.app(game); a.RemainingSeconds != 59*60 {
		t.Errorf("повтор команды: %+v", a)
	}
	// Продление компьютера запрет программы не снимает.
	f.setApps(10, rules.App{Path: editor, Name: "Блокнот", Banned: true})
	f.Extend(2, petya, "", rules.Grant{Minutes: 30}, f.now)
	if a := f.app(editor); a.State != rules.Banned {
		t.Errorf("блокнот: %+v", a)
	}
	if f.Extend(3, petya, game, rules.Grant{Minutes: 5}, f.now) == nil {
		t.Error("продлили программу, которой нет в списке")
	}
}

func TestAppCode(t *testing.T) {
	f := setup(t, 0)
	f.setApps(0, rules.App{Path: game, Name: "Игра", Banned: true})
	h, _ := bcrypt.GenerateFromPassword([]byte("246810"), bcrypt.MinCost)
	f.SetCode(string(h), f.now)
	if f.UnlockWithCode(petya, "000000", game, rules.Grant{Minutes: 30}, f.now) == nil {
		t.Error("неверный код подошёл")
	}
	if err := f.UnlockWithCode(petya, "246810", game, rules.Grant{Until: "13:30"}, f.now); err != nil {
		t.Fatal(err)
	}
	if a := f.app(game); a.State != rules.Extended || a.RemainingSeconds != 90*60 {
		t.Errorf("игра: %+v", a)
	}
	if e := f.Events(); e[len(e)-1].Text != ": Игра, разрешено до 13:30 по коду на компьютере" {
		t.Errorf("журнал: %q", e[len(e)-1].Text)
	}
	if f.UnlockWithCode(petya, "246810", "", rules.Grant{Until: "13:30"}, f.now) == nil {
		t.Error("компьютер продлили до часа")
	}
}

func TestForgetsOldApps(t *testing.T) {
	f := setup(t, 0)
	f.setApps(0, rules.App{Path: game, Name: "Игра", LimitMinutes: 30})
	f.run(time.Second, in(game))
	for i := range maxApps + 20 {
		f.run(time.Second, in(fmt.Sprintf(`C:\a\p%d.exe`, i)))
	}
	f.run(time.Second, in(`не путь`))
	if n := len(f.report(petya).Apps); n != maxApps {
		t.Errorf("помним %d программ", n)
	}
	if f.app(game).State != rules.Allowed || f.app(`C:\a\p0.exe`).Path != "" || f.app(fmt.Sprintf(`C:\a\p%d.exe`, maxApps+19)).Path == "" {
		t.Error("забыли не те программы")
	}
}
