package timekeeper

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
	"github.com/goosecrew/zontik/internal/testdir"
)

const petya, parent = "S-1-5-21-1", "S-1-5-21-2"

var noon = time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)

type fixture struct {
	*Keeper
	t    *testing.T
	path string
	now  time.Time
}

func setup(t *testing.T, limit int) *fixture {
	f := &fixture{t: t, path: filepath.Join(testdir.New(t), "time.json"), now: noon}
	f.reopen()
	f.setLimit(limit)
	return f
}

func (f *fixture) reopen() {
	f.Keeper = Open(f.path, slog.New(slog.NewTextHandler(f.t.Output(), nil)))
}

func (f *fixture) setLimit(minutes int) {
	f.t.Helper()
	if err := f.SetRules([]protocol.UserRules{{SID: petya, Settings: rules.Settings{LimitMinutes: minutes, ResetHour: 4}}}, f.now); err != nil {
		f.t.Fatal(err)
	}
}

// run прокручивает время посекундно, как настоящий цикл.
func (f *fixture) run(d time.Duration, sessions ...session.Session) {
	for end := f.now.Add(d); f.now.Before(end); {
		f.now = f.now.Add(time.Second)
		f.Tick(f.now, sessions)
	}
}

// unlock вводит код, как это делают окна.
func (f *fixture) unlock(sid, code, app string, g rules.Grant, now time.Time) error {
	_, err := f.UnlockWithCode(sid, code, app, g, now)
	return err
}

func (f *fixture) report(sid string) protocol.UserReport {
	f.t.Helper()
	for _, r := range f.Report(f.now) {
		if r.SID == sid {
			return r
		}
	}
	f.t.Fatalf("нет отчёта по %s", sid)
	return protocol.UserReport{}
}

func TestCountsOnlyPresentManagedUser(t *testing.T) {
	f := setup(t, 60)
	child := session.Session{SID: petya, Name: "Петя"}
	f.Tick(f.now, nil)
	f.run(10*time.Minute, child, child) // два сеанса время не удваивают
	f.run(10*time.Minute, session.Session{SID: petya, Name: "Петя", Locked: true})
	f.run(10*time.Minute, session.Session{SID: parent, Name: "Папа"})
	if r := f.report(petya); r.ActiveSeconds != 600 || r.RemainingSeconds != 3000 || r.Present {
		t.Errorf("Петя: %+v", r)
	}
	if r := f.report(parent); r.State != "" || r.ActiveSeconds != 0 || !r.Present {
		t.Errorf("Папа: %+v", r)
	}
}

func TestSleepIsNotCounted(t *testing.T) {
	f := setup(t, 60)
	child := session.Session{SID: petya, Name: "Петя"}
	f.run(time.Minute, child)
	before := f.report(petya).ActiveSeconds
	f.now = f.now.Add(3 * time.Hour)
	f.run(time.Minute, child)
	if got := f.report(petya).ActiveSeconds - before; got < 59 || got > 60 {
		t.Errorf("после сна засчитано %d с", got)
	}
}

func TestSurvivesRestart(t *testing.T) {
	f := setup(t, 10)
	child := session.Session{SID: petya, Name: "Петя"}
	f.run(20*time.Minute, child)
	if r := f.report(petya); r.State != rules.Limit || r.ActiveSeconds != 600 {
		t.Fatalf("до перезагрузки: %+v", r)
	}
	if err := f.Extend(7, petya, "", rules.Grant{Minutes: 30}, f.now); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(10 * time.Minute)
	f.reopen()
	r := f.report(petya)
	if r.State != rules.Extended || r.RemainingSeconds != 20*60 || r.ActiveSeconds != 600 {
		t.Errorf("после перезагрузки: %+v", r)
	}
	// Та же команда, доставленная ещё раз, ничего не добавляет.
	f.Extend(7, petya, "", rules.Grant{Minutes: 30}, f.now)
	if again := f.report(petya); again.RemainingSeconds != r.RemainingSeconds {
		t.Errorf("повторная команда продлила время: %+v", again)
	}
	f.Extend(8, petya, "", rules.Grant{Minutes: 5}, f.now)
	if next := f.report(petya); next.RemainingSeconds != 25*60 {
		t.Errorf("новая команда: %+v", next)
	}
}

func TestRulesChangeKeepsUsage(t *testing.T) {
	f := setup(t, 60)
	f.run(10*time.Minute, session.Session{SID: petya, Name: "Петя"})
	used := f.report(petya).ActiveSeconds
	f.setLimit(5)
	if r := f.report(petya); r.State != rules.Limit || r.ActiveSeconds != used {
		t.Errorf("после уменьшения лимита: %+v", r)
	}
	if err := f.SetRules([]protocol.UserRules{}, f.now); err != nil {
		t.Fatal(err)
	}
	if f.report(petya).State != "" {
		t.Error("контроль не выключился")
	}
	if f.Extend(1, petya, "", rules.Grant{Minutes: 30}, f.now) == nil {
		t.Error("продлено время без контроля")
	}
	if f.SetRules([]protocol.UserRules{{SID: petya, Settings: rules.Settings{LimitMinutes: -1}}}, f.now) == nil {
		t.Error("приняты некорректные правила")
	}
}

func TestDamagedFileStartsOver(t *testing.T) {
	f := setup(t, 60)
	if err := os.WriteFile(f.path, []byte("{мусор"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	if n := len(f.Report(f.now)); n != 0 {
		t.Errorf("пользователей: %d", n)
	}
	f.setLimit(60)
	if f.report(petya).State != rules.Allowed {
		t.Error("учёт не возобновился")
	}
}

func TestIdleIsNotCounted(t *testing.T) {
	f := setup(t, 60)
	f.Tick(f.now, nil)
	f.run(time.Minute, session.Session{SID: petya, Name: "Петя"})
	f.run(10*time.Minute, session.Session{SID: petya, Name: "Петя", Idle: true})
	if r := f.report(petya); r.ActiveSeconds != 60 || r.Present {
		t.Errorf("простой засчитан: %+v", r)
	}
}

func TestCode(t *testing.T) {
	f := setup(t, 1)
	child := session.Session{SID: petya, Name: "Петя"}
	f.run(2*time.Minute, child)
	if v, ok := f.View(petya, f.now); !ok || v.State != rules.Limit || v.HasCode || v.Opens.Hour() != 4 {
		t.Fatalf("экран: %+v %v", v, ok)
	}
	if f.unlock(petya, "", "", rules.Grant{Minutes: 30}, f.now) == nil {
		t.Fatal("пустой код подошёл, пока код не задан")
	}
	h, _ := bcrypt.GenerateFromPassword([]byte("246810"), bcrypt.MinCost)
	if err := f.SetCode(string(h), f.now); err != nil {
		t.Fatal(err)
	}

	for range maxFails {
		if f.unlock(petya, "000000", "", rules.Grant{Minutes: 30}, f.now) == nil {
			t.Fatal("подошёл неверный код")
		}
	}
	f.reopen() // перезапуск не сбрасывает паузу
	if f.unlock(petya, "246810", "", rules.Grant{Minutes: 30}, f.now) == nil {
		t.Fatal("код принят во время паузы")
	}
	f.now = f.now.Add(lockout)
	if err := f.unlock(petya, "246810", "", rules.Grant{Minutes: 30}, f.now); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.View(petya, f.now); v.State != rules.Extended || v.Remaining != 30*time.Minute {
		t.Errorf("после кода: %+v", v)
	}
	if f.unlock(parent, "246810", "", rules.Grant{Minutes: 30}, f.now) == nil {
		t.Error("продлено время пользователю без контроля")
	}

	sent := f.Events()
	if len(sent) != maxFails+4 { // ещё вход в Windows и исчерпанный лимит
		t.Fatalf("событий: %d", len(sent))
	}
	f.Event(f.now, "новое")
	f.Delivered(sent, nil, nil, f.now)
	f.reopen()
	if left := f.Events(); len(left) != 1 || left[0].Text != "новое" || left[0].ID <= sent[len(sent)-1].ID {
		t.Errorf("после отправки осталось %+v", left)
	}
}

func TestLockFromPanel(t *testing.T) {
	f := setup(t, 0)
	s := session.Session{SID: petya, Name: "Петя"}
	lock := func(id int64, on bool) {
		t.Helper()
		if err := f.Lock(id, petya, on, f.now); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, want rules.State, locked bool) {
		t.Helper()
		if r := f.report(petya); r.State != want || r.Locked != locked {
			t.Errorf("%s: %+v", what, r)
		}
	}
	if err := f.Lock(1, parent, true, f.now); err == nil {
		t.Error("закрыт компьютер того, кто не под контролем")
	}
	if err := f.Extend(2, petya, "", rules.Grant{Minutes: 60}, f.now); err != nil {
		t.Fatal(err)
	}
	lock(3, true)
	check("блокировка отменяет продление", rules.Locked, true)
	f.run(time.Minute, s)
	if r := f.report(petya); r.ActiveSeconds != 0 || r.ExtraSeconds != 0 {
		t.Errorf("под блокировкой время идёт: %+v", r)
	}
	if v, _ := f.View(petya, f.now); !v.Opens.IsZero() {
		t.Errorf("обещано открыться в %v", v.Opens)
	}
	f.Keeper.save(f.now)
	f.reopen()
	f.now = f.now.Add(48 * time.Hour)
	check("перезагрузка и новый день", rules.Locked, true)

	if err := f.Extend(4, petya, "", rules.Grant{Minutes: 30}, f.now); err != nil {
		t.Fatal(err)
	}
	check("продление открывает на время", rules.Extended, true)
	if r := f.report(petya); r.RemainingSeconds != 30*60 {
		t.Errorf("остаток %d с", r.RemainingSeconds)
	}
	lock(3, true) // повторная доставка старой команды
	check("повтор", rules.Extended, true)
	f.now = f.now.Add(31 * time.Minute)
	check("продление кончилось", rules.Locked, true)
	lock(5, false)
	check("открыт", rules.Allowed, false)

	lock(6, true)
	if err := f.SetRules([]protocol.UserRules{}, f.now); err != nil {
		t.Fatal(err)
	}
	f.setLimit(0)
	check("контроль выключали", rules.Allowed, false)
}

func voucher(id int64, sid, code string, minutes int, expires time.Time) protocol.Voucher {
	return protocol.Voucher{ID: id, SID: sid, Salt: "s", Hash: protocol.VoucherHash("s", code), Minutes: minutes, Expires: expires.Unix()}
}

func TestOneTimeCode(t *testing.T) {
	f := setup(t, 1)
	child := session.Session{SID: petya, Name: "Петя"}
	f.run(2*time.Minute, child)
	if v, _ := f.View(petya, f.now); v.State != rules.Limit || v.HasCode {
		t.Fatalf("до кода: %+v", v)
	}
	list := []protocol.Voucher{voucher(1, petya, "123456", 45, f.now.Add(time.Hour)), voucher(2, petya, "654321", 10, f.now.Add(-time.Minute)), voucher(3, parent, "111111", 30, f.now.Add(time.Hour))}
	if err := f.SetVouchers(list, f.now); err != nil {
		t.Fatal(err)
	}
	// Родительского кода нет, но поле для кода уже нужно.
	if v, _ := f.View(petya, f.now); !v.HasCode {
		t.Fatal("с одноразовым кодом поле не показано")
	}
	if err := f.unlock(petya, "654321", "", rules.Grant{Minutes: 30}, f.now); err == nil || !strings.Contains(err.Error(), "истёк") {
		t.Errorf("просроченный код: %v", err)
	}
	if err := f.unlock(petya, "111111", "", rules.Grant{Minutes: 30}, f.now); err == nil || !strings.Contains(err.Error(), "Неверный код") {
		t.Errorf("чужой код: %v", err)
	}
	// Время берётся из кода, а не из окна. Пробел, как в панели, не мешает.
	note, err := f.UnlockWithCode(petya, " 123 456 ", "", rules.Grant{Minutes: 5}, f.now)
	if err != nil || note != "Компьютер: продление на 45 мин" {
		t.Fatalf("код: %q, %v", note, err)
	}
	if v, _ := f.View(petya, f.now); v.State != rules.Extended || v.Remaining != 45*time.Minute {
		t.Errorf("после кода: %+v", v)
	}
	if e := f.Events(); e[len(e)-1].Text != "Петя: продление на 45 мин по одноразовому коду" {
		t.Errorf("журнал: %q", e[len(e)-1].Text)
	}
	if f.unlock(petya, "123456", "", rules.Grant{Minutes: 5}, f.now) == nil {
		t.Error("код сработал второй раз")
	}

	// Сервер ещё не знает, что код введён, и присылает его снова.
	f.reopen()
	if used := f.UsedVouchers(); len(used) != 1 || used[0].ID != 1 || used[0].Time != f.now.Unix() {
		t.Fatalf("использованные: %+v", used)
	}
	f.SetVouchers(list, f.now)
	if f.unlock(petya, "123456", "", rules.Grant{Minutes: 5}, f.now) == nil {
		t.Error("код сработал после повторной доставки")
	}
	// Сервер узнал и перестал его присылать: помнить больше незачем.
	f.SetVouchers(list[1:], f.now)
	if used := f.UsedVouchers(); len(used) != 0 {
		t.Errorf("использованные после ответа сервера: %+v", used)
	}
}

func TestOverview(t *testing.T) {
	f := setup(t, 60)
	f.run(10*time.Minute, session.Session{SID: petya, Name: "Петя"}, session.Session{SID: parent, Name: "Папа"})
	f.SetLink("нет связи с сервером")
	o := f.Overview(f.now)
	if len(o.Users) != 1 || o.Users[0].Name != "Петя" || o.Users[0].Remaining != 50*time.Minute+time.Second || !o.Users[0].Present || o.HasCode || o.Link == "" {
		t.Errorf("сводка: %+v", o)
	}
	f.SetVouchers([]protocol.Voucher{voucher(1, petya, "123456", 30, f.now.Add(time.Hour))}, f.now)
	if !f.Overview(f.now).HasCode {
		t.Error("одноразовый код не учтён")
	}
	if !f.Welcome(parent, "Папа", f.now) || f.Welcome(parent, "Папа", f.now) {
		t.Error("подсказка должна показаться один раз")
	}
	f.reopen()
	if f.Welcome(parent, "Папа", f.now) {
		t.Error("подсказка показана снова после перезапуска")
	}
}
