package server

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

func TestTimeSettingsAndExtension(t *testing.T) {
	t.Parallel()
	f, ctx := setup(t), context.Background()
	f.login(password)
	code, _ := f.store.NewEnrollCode("ПК")
	id, token, err := f.store.Enroll(code, "PC")
	if err != nil {
		t.Fatal(err)
	}
	api := client.Client{Server: f.url, Token: token}
	sync := func(users ...protocol.UserReport) protocol.SyncResponse {
		t.Helper()
		resp, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.1.0", OS: "windows", Arch: "amd64", Users: users})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	const sid = "S-1-5-21-1-2-3-1001"
	base := "/devices/" + id + "/users/" + sid

	// Пустой список правил отличается от «ничего не сказал».
	if resp := sync(protocol.UserReport{SID: sid, Name: "Петя", Present: true}, protocol.UserReport{SID: "../x", Name: "чужой"}); resp.Rules == nil || len(resp.Rules) != 0 {
		t.Fatalf("правила до настройки: %+v", resp.Rules)
	}
	if _, page := f.get("/devices/" + id); !strings.Contains(page, "Петя") || strings.Contains(page, "чужой") {
		t.Error("список пользователей неверен")
	}
	if c, _ := f.post(base+"/extend", url.Values{"minutes": {"30"}}); c != http.StatusConflict {
		t.Errorf("продление без контроля: код %d", c)
	}

	form := url.Values{"managed": {"1"}, "hours": {"1"}, "minutes": {"30"}, "from": {"08:00"}, "to": {"21:00"}, "reset": {"4"}}
	if c, _ := f.post(base+"/settings", form); c != http.StatusOK {
		t.Fatalf("настройки не сохранились: код %d", c)
	}
	report := protocol.UserReport{SID: sid, Name: "Петя", State: rules.Allowed, ActiveSeconds: 1200, RemainingSeconds: 4200}
	want := protocol.UserRules{SID: sid, Settings: rules.Settings{LimitMinutes: 90, From: 480, To: 1260, ResetHour: 4}}
	if resp := sync(report); len(resp.Rules) != 1 || !reflect.DeepEqual(resp.Rules[0], want) {
		t.Fatalf("правила: %+v", resp.Rules)
	}
	if _, page := f.get("/devices/" + id); !strings.Contains(page, "осталось 1 ч 10 мин") || !strings.Contains(page, "20 мин из 1 ч 30 мин") {
		t.Error("остаток не показан")
	}

	for name, bad := range map[string]url.Values{
		"лимит больше суток": {"hours": {"25"}},
		"только начало":      {"from": {"08:00"}},
		"не число":           {"hours": {"abc"}},
		"сброс":              {"reset": {"24"}},
	} {
		if c, _ := f.post(base+"/settings", bad); c != http.StatusBadRequest {
			t.Errorf("%s: код %d", name, c)
		}
	}
	for _, m := range []string{"0", "-5", "721", "x"} {
		if c, _ := f.post(base+"/extend", url.Values{"minutes": {m}}); c != http.StatusBadRequest {
			t.Errorf("продление на %s: код %d", m, c)
		}
	}

	f.post(base+"/extend", url.Values{"minutes": {"30"}})
	report.State = rules.Limit
	resp := sync(report)
	if len(resp.Commands) != 1 || resp.Commands[0].Type != protocol.CommandExtend || resp.Commands[0].SID != sid || resp.Commands[0].Minutes != 30 {
		t.Errorf("команды: %+v", resp.Commands)
	}
	if _, page := f.get("/journal"); !strings.Contains(page, "дневной лимит исчерпан") || !strings.Contains(page, "продление на 30 мин") {
		t.Error("событий нет в журнале")
	}

	f.post(base+"/settings", url.Values{"reset": {"4"}})
	if resp := sync(report); len(resp.Rules) != 0 {
		t.Error("контроль не выключился")
	}
}

func TestChildCodeAndAgentEvents(t *testing.T) {
	t.Parallel()
	f, ctx := setup(t), context.Background()
	f.login(password)
	enroll, _ := f.store.NewEnrollCode("ПК")
	_, token, err := f.store.Enroll(enroll, "PC")
	if err != nil {
		t.Fatal(err)
	}
	api := client.Client{Server: f.url, Token: token}
	sync := func(events ...protocol.AgentEvent) protocol.SyncResponse {
		t.Helper()
		resp, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.1.0", OS: "windows", Arch: "amd64", Events: events})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	if sync().CodeHash != "" {
		t.Error("код появился сам")
	}
	for _, bad := range []string{"", "12345", strings.Repeat("1", 65)} {
		if c, _ := f.post("/code", url.Values{"code": {bad}}); c != http.StatusBadRequest {
			t.Errorf("код %q: ответ %d", bad, c)
		}
	}
	if c, _ := f.post("/code", url.Values{"code": {"246810"}}); c != http.StatusOK {
		t.Fatalf("код не сохранился: %d", c)
	}
	if h := sync().CodeHash; bcrypt.CompareHashAndPassword([]byte(h), []byte("246810")) != nil {
		t.Errorf("агент получил %q", h)
	}
	if !f.store.CheckPassword(password) {
		t.Error("смена кода затронула пароль панели")
	}

	first, second := protocol.AgentEvent{ID: 1, Time: 1, Text: "первое"}, protocol.AgentEvent{ID: 2, Time: 2, Text: "второе"}
	sync(first)
	sync(first, second) // ответ на прошлый запрос потерялся
	_, page := f.get("/journal")
	if strings.Count(page, "первое") != 1 || strings.Count(page, "второе") != 1 {
		t.Error("события в журнале потеряны или повторяются")
	}
}

func TestLockFromPanel(t *testing.T) {
	t.Parallel()
	const sid = "S-1-5-21-1-2-3-1001"
	f, ctx := setup(t), context.Background()
	f.login(password)
	enroll, _ := f.store.NewEnrollCode("ПК")
	id, token, err := f.store.Enroll(enroll, "PC")
	if err != nil {
		t.Fatal(err)
	}
	api := client.Client{Server: f.url, Token: token}
	report := protocol.UserReport{SID: sid, Name: "Петя", State: rules.Allowed, RemainingSeconds: -1}
	sync := func(results ...protocol.CommandResult) []protocol.Command {
		t.Helper()
		resp, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.1.0", OS: "windows", Arch: "amd64", Users: []protocol.UserReport{report}, Results: results})
		if err != nil {
			t.Fatal(err)
		}
		return resp.Commands
	}
	page := func(want, not string) {
		t.Helper()
		if _, p := f.get("/devices/" + id); !strings.Contains(p, want) || strings.Contains(p, not) {
			t.Errorf("на странице нет %q или есть %q", want, not)
		}
	}
	base := "/devices/" + id + "/users/" + sid
	sync()
	if c, _ := f.post(base+"/lock", url.Values{"locked": {"1"}}); c != http.StatusConflict {
		t.Errorf("блокировка без контроля: код %d", c)
	}
	f.post(base+"/settings", url.Values{"managed": {"1"}})
	page("Закрыть компьютер", "Открыть компьютер")
	if c, _ := f.post(base+"/lock", url.Values{}); c != http.StatusBadRequest {
		t.Errorf("пустая команда: код %d", c)
	}

	f.post(base+"/lock", url.Values{"locked": {"1"}})
	page("Открыть компьютер", "Закрыть компьютер")
	page("Закроется, как только", "не выполнено")
	// Компьютер неделю был выключен: сообщение устарело, а блокировка нет.
	f.post("/devices/"+id+"/message", url.Values{"text": {"ужинать"}})
	now := f.store.now
	f.store.now = func() time.Time { return now().Add(7 * 24 * time.Hour) }
	got := sync()
	f.store.now = now
	if len(got) != 1 || got[0].Type != protocol.CommandLock || got[0].SID != sid {
		t.Fatalf("команды: %+v", got)
	}

	report.State, report.Locked = rules.Locked, true
	sync(protocol.CommandResult{ID: got[0].ID})
	page("закрыт из панели", "как только компьютер")
	report.State = rules.Extended
	sync()
	page("потом компьютер закроется снова", "Закрыть компьютер")
	f.post(base+"/lock", url.Values{"locked": {"0"}})
	page("Откроется, как только", "Открыть компьютер")
}
