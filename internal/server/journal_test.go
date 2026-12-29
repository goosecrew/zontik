package server

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/protocol"
)

func TestJournal(t *testing.T) {
	t.Parallel()
	f, ctx := setup(t), context.Background()
	now := time.Date(2026, 12, 30, 2, 0, 0, 0, time.Local) // ночь ещё относится к 29-му
	f.store.now = func() time.Time { return now }
	f.login(password)
	code, _ := f.store.NewEnrollCode("ПК")
	id, token, err := f.store.Enroll(code, "PC")
	if err != nil {
		t.Fatal(err)
	}
	api := client.Client{Server: f.url, Token: token}
	const sid = "S-1-5-21-1-2-3-1001"
	sync := func(events []protocol.AgentEvent, days ...protocol.DayReport) {
		t.Helper()
		if _, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.1.0", OS: "windows", Arch: "amd64", Events: events, Days: days,
			Users: []protocol.UserReport{{SID: sid, Name: "Петя"}}}); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(path string) [][]string {
		t.Helper()
		c, body := f.get(path)
		text, ok := strings.CutPrefix(body, "\ufeff")
		if c != http.StatusOK || !ok {
			t.Fatalf("%s: код %d, начало %q", path, c, body[:min(20, len(body))])
		}
		r := csv.NewReader(strings.NewReader(text))
		r.Comma = ';'
		out, err := r.ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	game := protocol.DayApp{Path: `C:\Games\game.exe`, Name: "=Игра;1", Seconds: 3600}
	today := protocol.DayReport{SID: sid, Day: "2026-12-29", ActiveSeconds: 3600, ExtraSeconds: 1800, IdleSeconds: 600, Apps: []protocol.DayApp{game}}
	less := today // учёт на компьютере потерялся и начался заново
	less.ActiveSeconds, less.ExtraSeconds, less.Apps = 5, 0, []protocol.DayApp{{Path: game.Path, Name: "Новое имя", Seconds: 3}}
	sync([]protocol.AgentEvent{{ID: 1, Time: now.Unix() - 60, Text: "Петя: вход в Windows"}, {ID: 2, Time: now.AddDate(0, 0, -3).Unix(), Text: "давнее"}},
		today, less,
		protocol.DayReport{SID: sid, Day: "2026-12-20", ActiveSeconds: 60},
		protocol.DayReport{SID: sid, Day: "2026-12-19"}, // пустой день не нужен
		protocol.DayReport{SID: "S-1-5-21-9", Day: "2026-12-29", ActiveSeconds: 60},
		protocol.DayReport{SID: sid, Day: "2030-01-01", ActiveSeconds: 60},
		protocol.DayReport{SID: sid, Day: "вчера", ActiveSeconds: 60})

	want := [][]string{
		{"Дата", "Компьютер", "Пользователь", "Что", "Программа", "Время", "Путь"},
		{"29.12.2026", "ПК", "Петя", "За компьютером", "", "1:30:00", ""},
		{"29.12.2026", "ПК", "Петя", "Из них по продлению", "", "0:30:00", ""},
		{"29.12.2026", "ПК", "Петя", "Простой", "", "0:10:00", ""},
		{"29.12.2026", "ПК", "Петя", "Программа", "'=Игра;1", "1:00:00", game.Path},
	}
	got := rows("/journal/time.csv?period=day")
	if len(got) != len(want) {
		t.Fatalf("время за день: %q", got)
	}
	for i := range want {
		if strings.Join(got[i], "|") != strings.Join(want[i], "|") {
			t.Errorf("строка %d: %q", i, got[i])
		}
	}
	if n := len(rows("/journal/time.csv?period=week")); n != 5 {
		t.Errorf("неделя: %d строк", n)
	}
	if n := len(rows("/journal/time.csv?period=month")); n != 8 {
		t.Errorf("месяц: %d строк", n)
	}

	events := func(period string) string {
		var b strings.Builder
		for _, r := range rows("/journal/events.csv?period=" + period) {
			b.WriteString(strings.Join(r, "|") + "\n")
		}
		return b.String()
	}
	if e := events("day"); !strings.Contains(e, "30.12.2026 01:59:00|ПК|Петя: вход в Windows|агент") || strings.Contains(e, "давнее") {
		t.Errorf("события за день: %s", e)
	}
	if !strings.Contains(events("week"), "давнее") {
		t.Error("за неделю нет давнего события")
	}
	if _, page := f.get("/journal?period=day"); !strings.Contains(page, "вт, 29.12.2026") || !strings.Contains(page, "1 ч 30 мин") || !strings.Contains(page, "=Игра;1") || strings.Contains(page, "давнее") {
		t.Error("страница за день неверна")
	}

	for _, bad := range []string{"", "0", "-1", "3651", "x"} {
		if c, _ := f.post("/journal/keep", url.Values{"days": {bad}}); c != http.StatusBadRequest {
			t.Errorf("срок %q: код %d", bad, c)
		}
	}
	f.post("/journal/keep", url.Values{"days": {"2"}})
	if e := events("all"); strings.Contains(e, "давнее") || !strings.Contains(e, "90 дн. → 2 дн.") {
		t.Errorf("после смены срока: %s", e)
	}
	if n := len(rows("/journal/time.csv?period=all")); n != 5 {
		t.Errorf("время после смены срока: %d строк", n)
	}

	f.post("/devices/"+id+"/delete", nil)
	if n := len(rows("/journal/time.csv?period=all")); n != 1 {
		t.Errorf("время удалённого компьютера: %d строк", n)
	}
	if !strings.Contains(events("all"), "вход в Windows") {
		t.Error("события пропали вместе с компьютером")
	}
}

func TestManyEventsFitInFile(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.login(password)
	for range shownEvents + 5 {
		if err := f.store.Log("веб", "", "проба"); err != nil {
			t.Fatal(err)
		}
	}
	if _, page := f.get("/journal"); strings.Count(page, "проба") != shownEvents || !strings.Contains(page, "В файле CSV будут все") {
		t.Errorf("на странице %d записей", strings.Count(page, "проба"))
	}
	if _, file := f.get("/journal/events.csv"); strings.Count(file, "проба") != shownEvents+5 {
		t.Errorf("в файле %d записей", strings.Count(file, "проба"))
	}
	if c, _ := f.get("/journal?period=нет"); c != http.StatusOK {
		t.Errorf("неизвестный период: код %d", c)
	}
}
