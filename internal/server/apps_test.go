package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/testdir"
)

func TestAppLimits(t *testing.T) {
	t.Parallel()
	const sid, game, chrome = "S-1-5-21-1-2-3-1001", `C:\Games\Game.exe`, `C:\Program Files\Chrome\chrome.exe`
	f, ctx := setup(t), context.Background()
	f.login(password)
	enroll, _ := f.store.NewEnrollCode("ПК")
	id, token, err := f.store.Enroll(enroll, "PC")
	if err != nil {
		t.Fatal(err)
	}
	api := client.Client{Server: f.url, Token: token}
	report := protocol.UserReport{SID: sid, Name: "Петя", Present: true, State: rules.Allowed, RemainingSeconds: -1, Apps: []protocol.AppReport{
		{Path: chrome, Name: "Google <Chrome>", UsedSeconds: 1200, Active: true},
		{Path: `C:\a.exe`}, {Path: "не путь", Name: "лишнее"},
	}}
	sync := func() protocol.SyncResponse {
		t.Helper()
		resp, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.1.0", OS: "windows", Arch: "amd64", Users: []protocol.UserReport{report}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	sync()
	device := "/devices/" + id
	base := device + "/users/" + sid
	if c, _ := f.post(base+"/apps", url.Values{"seen": {chrome}, "banned": {"1"}}); c != http.StatusConflict {
		t.Errorf("ограничение без контроля: код %d", c)
	}
	f.post(base+"/settings", url.Values{"managed": {"1"}})
	if _, page := f.get(device); !strings.Contains(page, "Google &lt;Chrome&gt; (сегодня 20 мин)") || !strings.Contains(page, "сейчас за компьютером: Google") || strings.Contains(page, "лишнее") {
		t.Error("замеченных программ нет на странице")
	}

	for name, bad := range map[string]url.Values{
		"без ограничений": {"seen": {chrome}},
		"без пути":        {"banned": {"1"}},
		"не exe":          {"path": {`C:\a.txt`}, "banned": {"1"}},
		"много":           {"seen": {chrome}, "hours": {"25"}},
	} {
		if c, _ := f.post(base+"/apps", bad); c != http.StatusBadRequest {
			t.Errorf("%s: код %d", name, c)
		}
	}
	f.post(base+"/apps", url.Values{"seen": {chrome}, "hours": {"1"}, "from": {"08:00"}, "to": {"21:00"}})
	f.post(base+"/apps", url.Values{"seen": {""}, "path": {`"` + game + `"`}, "banned": {"1"}})
	f.post(base+"/apps", url.Values{"path": {strings.ToUpper(chrome)}, "minutes": {"30"}}) // та же программа
	want := []rules.App{{Path: game, Name: "Game", Banned: true}, {Path: strings.ToUpper(chrome), Name: "Google <Chrome>", LimitMinutes: 30}}
	resp := sync()
	if len(resp.Rules) != 1 || !reflect.DeepEqual(resp.Rules[0].Apps, want) {
		t.Fatalf("правила: %+v", resp.Rules)
	}

	report.Apps = []protocol.AppReport{{Path: chrome, Name: "Google", UsedSeconds: 1800, State: rules.Limit}, {Path: game, State: rules.Banned}}
	sync()
	if _, page := f.get(device); !strings.Contains(page, "лимит вышел") || !strings.Contains(page, "30 мин в день") {
		t.Error("состояние программы не показано")
	}
	for name, bad := range map[string]url.Values{
		"ноль":        {"kind": {"window"}, "minutes": {"0"}},
		"до никогда":  {"kind": {"until"}},
		"до 25 часов": {"kind": {"until"}, "until": {"25:00"}},
	} {
		bad.Set("path", chrome)
		if c, _ := f.post(base+"/apps/extend", bad); c != http.StatusBadRequest {
			t.Errorf("%s: код %d", name, c)
		}
	}
	if c, _ := f.post(base+"/apps/extend", url.Values{"path": {`C:\b.exe`}, "minutes": {"5"}}); c != http.StatusNotFound {
		t.Errorf("чужая программа: код %d", c)
	}
	f.post(base+"/apps/extend", url.Values{"path": {chrome}, "kind": {"limit"}, "minutes": {"15"}})
	f.post(base+"/apps/extend", url.Values{"path": {game}, "kind": {"until"}, "minutes": {"30"}, "until": {"22:00"}})
	resp = sync()
	if len(resp.Commands) != 2 || resp.Commands[0].Type != protocol.CommandExtendApp || resp.Commands[0].SID != sid || *resp.Commands[0].Grant != (rules.Grant{Minutes: 15, Limit: true}) ||
		resp.Commands[1].App != game || *resp.Commands[1].Grant != (rules.Grant{Until: "22:00"}) {
		t.Errorf("команды: %+v", resp.Commands)
	}
	if _, page := f.get("/journal"); !strings.Contains(page, "Петя: Game, разрешено до 22:00") {
		t.Error("продления нет в журнале")
	}

	f.post(base+"/apps/delete", url.Values{"path": {game}})
	if resp := sync(); len(resp.Rules[0].Apps) != 1 {
		t.Errorf("после удаления: %+v", resp.Rules)
	}
}

// База, созданная до лимитов программ, должна открыться и принимать команды.
func TestOldDatabaseGetsNewColumns(t *testing.T) {
	path := filepath.Join(testdir.New(t), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE commands (id INTEGER PRIMARY KEY AUTOINCREMENT, device_id TEXT NOT NULL, type TEXT NOT NULL, text TEXT NOT NULL,
		sid TEXT NOT NULL DEFAULT '', minutes INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 { // второй раз колонки уже есть
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddCommand("x", protocol.Command{Type: "extend_app", App: "a", Grant: &rules.Grant{Minutes: 5}}); err != nil {
			t.Error(err)
		}
		if c, err := s.PendingCommands("x"); err != nil || len(c) == 0 || c[0].Grant.Minutes != 5 {
			t.Errorf("команды: %+v, %v", c, err)
		}
		s.Close()
	}
}
