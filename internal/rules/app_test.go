package rules

import (
	"strings"
	"testing"
	"time"
)

const game = `C:\Games\Game.exe`

var day4 = Settings{ResetHour: 4}

func TestAppStatus(t *testing.T) {
	limited := App{Path: game, LimitMinutes: 60}
	evening := App{Path: game, LimitMinutes: 60, From: 8 * 60, To: 21 * 60}
	hours := App{Path: game, From: 8 * 60, To: 21 * 60}
	banned := App{Path: game, Banned: true}
	for name, c := range map[string]struct {
		a    App
		u    AppUsage
		now  time.Time
		want Status
	}{
		"не ограничена":                {App{}, AppUsage{Active: 9 * time.Hour}, at(29, 12, 0), Status{Allowed, Unlimited}},
		"лимит":                        {limited, AppUsage{Active: 20 * time.Minute}, at(29, 12, 0), Status{Allowed, 40 * time.Minute}},
		"минуты на завершение":         {limited, AppUsage{Active: time.Hour, GraceEnd: at(29, 12, 10)}, at(29, 12, 3), Status{Grace, 7 * time.Minute}},
		"завершение ещё не началось":   {limited, AppUsage{Active: time.Hour}, at(29, 12, 3), Status{Grace, 10 * time.Minute}},
		"лимит вышел":                  {limited, AppUsage{Active: time.Hour, GraceEnd: at(29, 12, 10)}, at(29, 12, 10), Status{Limit, 0}},
		"лимит вырос":                  {limited, AppUsage{Active: time.Hour, Bonus: 30 * time.Minute, GraceEnd: at(29, 12, 10)}, at(29, 12, 10), Status{Allowed, 30 * time.Minute}},
		"часы раньше лимита":           {evening, AppUsage{}, at(29, 20, 30), Status{Allowed, 30 * time.Minute}},
		"часы режут завершение":        {evening, AppUsage{Active: time.Hour, GraceEnd: at(29, 21, 5)}, at(29, 20, 55), Status{Grace, 5 * time.Minute}},
		"запрещённые часы":             {hours, AppUsage{}, at(29, 21, 0), Status{Hours, 0}},
		"только часы":                  {hours, AppUsage{Active: 9 * time.Hour}, at(29, 20, 0), Status{Allowed, time.Hour}},
		"запрет":                       {banned, AppUsage{}, at(29, 12, 0), Status{Banned, 0}},
		"запрет, окно":                 {banned, AppUsage{WindowEnd: at(29, 12, 30)}, at(29, 12, 0), Status{Extended, 30 * time.Minute}},
		"запрет, окно кончилось":       {banned, AppUsage{WindowEnd: at(29, 12, 30)}, at(29, 12, 30), Status{Banned, 0}},
		"запрет, добавленное":          {banned, AppUsage{Active: 10 * time.Minute, Bonus: 30 * time.Minute}, at(29, 12, 0), Status{Allowed, 20 * time.Minute}},
		"запрет, добавленное вышло":    {banned, AppUsage{Active: 30 * time.Minute, Bonus: 30 * time.Minute, GraceEnd: at(29, 12, 0)}, at(29, 12, 0), Status{Banned, 0}},
		"запрет возвращается утром":    {banned, AppUsage{Bonus: 30 * time.Minute}, at(29, 3, 50), Status{Allowed, 10 * time.Minute}},
		"окно не тратит лимит":         {limited, AppUsage{Active: 40 * time.Minute, WindowEnd: at(29, 12, 30)}, at(29, 12, 0), Status{Extended, 50 * time.Minute}},
		"окно вне часов":               {evening, AppUsage{WindowEnd: at(29, 22, 0)}, at(29, 21, 30), Status{Extended, 30 * time.Minute}},
		"утром новый лимит":            {limited, AppUsage{Active: 50 * time.Minute}, at(29, 3, 55), Status{Allowed, 65 * time.Minute}},
		"утром новый лимит, без роста": {limited, AppUsage{Active: 50 * time.Minute, Bonus: time.Hour}, at(29, 3, 55), Status{Allowed, 65 * time.Minute}},
	} {
		if got := c.u.Status(c.a, day4, c.now); got != c.want {
			t.Errorf("%s: получили %+v, ждали %+v", name, got, c.want)
		}
	}
}

// Весь путь по секундам: лимит, десять минут на завершение, закрыто, добавка.
func TestAppSpend(t *testing.T) {
	a, u, now := App{Path: game, LimitMinutes: 30}, AppUsage{}, at(29, 12, 0)
	run := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); {
			now = now.Add(time.Second)
			u.Spend(a, day4, now, time.Second)
		}
	}
	state := func(want State) {
		t.Helper()
		if got := u.Status(a, day4, now); got.State != want {
			t.Errorf("%s: получили %+v, ждали %s", now.Format("15:04:05"), got, want)
		}
	}
	run(30*time.Minute - time.Second)
	state(Allowed)
	run(time.Second)
	state(Grace)
	run(10*time.Minute - time.Second)
	state(Grace)
	run(time.Hour)
	state(Limit)
	if u.Active != 30*time.Minute || u.Extra > 10*time.Minute || u.Extra < 10*time.Minute-2*time.Second {
		t.Errorf("учёт: %+v", u)
	}
	if o := u.Opens(a, day4, now); !o.Equal(at(30, 4, 0)) {
		t.Errorf("откроется %v", o)
	}

	if err := u.Extend(a, day4, now, Grant{Minutes: 15, Limit: true}); err != nil {
		t.Fatal(err)
	}
	run(15 * time.Minute)
	state(Grace) // после добавки снова есть минуты на завершение
	run(10 * time.Minute)
	state(Limit)

	// Разовое окно идёт по часам, даже если программа свёрнута.
	for range 2 {
		if err := u.Extend(a, day4, now, Grant{Minutes: 15}); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(29 * time.Minute)
	state(Extended)
	now = now.Add(time.Minute)
	state(Limit)
}

func TestAppExtend(t *testing.T) {
	limited := App{Path: game, LimitMinutes: 60}
	hours := App{Path: game, From: 8 * 60, To: 21 * 60}
	both := App{Path: game, LimitMinutes: 60, From: 8 * 60, To: 21 * 60}
	for name, c := range map[string]struct {
		a    App
		now  time.Time
		g    Grant
		want time.Time // нулевое: ждём отказ
	}{
		"до часа": {limited, at(29, 18, 0), Grant{Until: "22:00"}, at(29, 22, 0)},
		"до часа после полуночи":   {limited, at(29, 23, 0), Grant{Until: "01:30"}, at(30, 1, 30)},
		"до сброса":                {limited, at(29, 23, 0), Grant{Until: "04:00"}, at(30, 4, 0)},
		"время прошло":             {limited, at(29, 18, 0), Grant{Until: "17:00"}, time.Time{}},
		"вне часов":                {hours, at(29, 22, 0), Grant{Minutes: 30}, at(29, 22, 30)},
		"не дальше сброса":         {limited, at(29, 3, 0), Grant{Minutes: 720}, at(29, 4, 0)},
		"не ограничена":            {App{Path: game}, at(29, 12, 0), Grant{Minutes: 30}, time.Time{}},
		"лимита нет":               {hours, at(29, 12, 0), Grant{Minutes: 30, Limit: true}, time.Time{}},
		"лимит в запрещённые часы": {both, at(29, 22, 0), Grant{Minutes: 30, Limit: true}, time.Time{}},
		"ноль":          {limited, at(29, 12, 0), Grant{}, time.Time{}},
		"много":         {limited, at(29, 12, 0), Grant{Minutes: 721}, time.Time{}},
		"не время":      {limited, at(29, 12, 0), Grant{Until: "25:00"}, time.Time{}},
		"и то и другое": {limited, at(29, 12, 0), Grant{Until: "22:00", Minutes: 5}, time.Time{}},
	} {
		var u AppUsage
		err := u.Extend(c.a, day4, c.now, c.g)
		if (err != nil) != c.want.IsZero() || !u.WindowEnd.Equal(c.want) {
			t.Errorf("%s: окно до %v, ошибка %v", name, u.WindowEnd, err)
		}
	}

	// Лимит уменьшили с часа до получаса: добавленные минуты всё равно рабочие.
	u := AppUsage{Active: time.Hour}
	u.Extend(App{Path: game, LimitMinutes: 30}, day4, at(29, 12, 0), Grant{Minutes: 20, Limit: true})
	if st := u.Status(App{Path: game, LimitMinutes: 30}, day4, at(29, 12, 0)); st != (Status{Allowed, 20 * time.Minute}) {
		t.Errorf("после уменьшения лимита: %+v", st)
	}
}

func TestAppKey(t *testing.T) {
	for _, same := range [][2]string{
		{game, `c:\games\GAME.EXE`},
		{game, `"C:/Games/Game.exe" `},
		{game, `\\?\C:\Games\Game.exe`},
		{`C:\Игры\Игра.exe`, `c:\ИГРЫ\игра.EXE`},
		{`C:\U\Discord\app-1.0.9034\Discord.exe`, `C:\U\Discord\app-1.0.9100\Discord.exe`},
		{`C:\U\Roblox\Versions\version-0ab1c2\RobloxPlayerBeta.exe`, `C:\U\Roblox\Versions\version-ffe012\RobloxPlayerBeta.exe`},
		{`C:\Program Files\WindowsApps\Microsoft.MinecraftUWP_1.21.0.0_x64__8wekyb3d8bbwe\Minecraft.Windows.exe`,
			`C:\Program Files\WindowsApps\Microsoft.MinecraftUWP_1.22.5.0_x64__8wekyb3d8bbwe\Minecraft.Windows.exe`},
	} {
		if a, b := AppKey(same[0]), AppKey(same[1]); a != b {
			t.Errorf("%q и %q", a, b)
		}
	}
	for _, other := range []string{`C:\Games2\Game.exe`, `D:\Games\Game.exe`, `C:\Games\Game2.exe`} {
		if AppKey(game) == AppKey(other) {
			t.Errorf("%q принята за %q", other, game)
		}
	}
	if AppKey(`C:\Program Files\WindowsApps\A_1.0_x64__x\a.exe`) == AppKey(`C:\Program Files\WindowsApps\B_1.0_x64__x\a.exe`) {
		t.Error("разные программы из Store совпали")
	}
}

func TestAppValidate(t *testing.T) {
	for _, good := range []string{game, `D:\a.exe`, `\\nas\games\a b.exe`, `C:\Игры\Игра (2).EXE`} {
		if err := (App{Path: good}).Validate(); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"", "game.exe", `C:\Games\`, `C:\Games\readme.txt`, `C:\a?.exe`, "C:\\a\n.exe", `%APPDATA%\a.exe`, `C:\` + strings.Repeat("a", 1000) + `.exe`} {
		if (App{Path: bad}).Validate() == nil {
			t.Errorf("принят путь %.40q", bad)
		}
	}
	if (App{Path: game, LimitMinutes: 1441}).Validate() == nil || (App{Path: game, From: -1}).Validate() == nil {
		t.Error("приняты неверные ограничения")
	}
}
