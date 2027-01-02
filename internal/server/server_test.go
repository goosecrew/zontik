package server

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/testdir"
)

const password = "correct horse"

type fixture struct {
	t        *testing.T
	store    *Store
	releases string
	url      string
	browser  *http.Client
	skew     atomic.Int64
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, releases: testdir.New(t)}
	store, err := OpenStore(filepath.Join(testdir.New(t), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.now = func() time.Time { return time.Now().Add(time.Duration(f.skew.Load())) }
	f.store = store
	if err := store.SetPassword(password); err != nil {
		t.Fatal(err)
	}
	app, err := New(store, Releases(f.releases), "http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	f.url, f.browser = srv.URL, &http.Client{Jar: jar}
	return f
}

func (f *fixture) publish(v string) {
	f.t.Helper()
	exe := []byte("agent " + v)
	sum := sha256.Sum256(exe)
	_, key, _ := ed25519.GenerateKey(nil)
	s, err := signing.Sign(key, signing.Manifest{Name: signing.AgentName, Version: v, OS: "windows", Arch: "amd64", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(exe))})
	if err != nil {
		f.t.Fatal(err)
	}
	dir := filepath.Join(f.releases, v)
	os.Mkdir(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, device.AgentExe), exe, 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := device.WriteJSON(filepath.Join(dir, device.ManifestFile), s); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) post(path string, form url.Values) (int, string) {
	f.t.Helper()
	resp, err := f.browser.PostForm(f.url+path, form)
	return f.read(resp, err)
}

func (f *fixture) get(path string) (int, string) {
	f.t.Helper()
	resp, err := f.browser.Get(f.url + path)
	return f.read(resp, err)
}

func (f *fixture) read(resp *http.Response, err error) (int, string) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (f *fixture) login(p string) (int, string) {
	return f.post("/login", url.Values{"password": {p}})
}

func TestFullCycle(t *testing.T) {
	t.Parallel()
	f, ctx := setup(t), context.Background()
	f.publish("0.1.0")
	f.login(password)
	_, page := f.post("/devices", url.Values{"name": {"<b>Петя</b>"}})
	if strings.Contains(page, "<b>Петя") {
		t.Error("название не экранировано")
	}
	code := regexp.MustCompile(`class="code">([A-Z2-9]{4}-[A-Z2-9]{4})<`).FindStringSubmatch(page)
	if code == nil {
		t.Fatalf("на странице нет кода: %s", page)
	}
	enroll := protocol.EnrollRequest{Code: strings.ToLower(code[1]), Hostname: "PC", OS: "windows", Arch: "amd64"}
	dev, err := client.Client{Server: f.url}.Enroll(ctx, enroll)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (client.Client{Server: f.url}).Enroll(ctx, enroll); err == nil {
		t.Error("код сработал второй раз")
	}

	api := client.Client{Server: f.url, Token: dev.Token}
	req := protocol.SyncRequest{Version: "0.1.0", Hostname: "PC", OS: "windows", Arch: "amd64"}
	resp, err := api.Sync(ctx, req)
	if err != nil || resp.Update != nil || len(resp.Commands) != 0 {
		t.Fatalf("первый Sync: %+v, %v", resp, err)
	}

	// Команда доходит, результат возвращается, повторно она не выдаётся.
	f.post("/devices/"+dev.DeviceID+"/message", url.Values{"text": {"Пора ужинать"}})
	resp, _ = api.Sync(ctx, req)
	if len(resp.Commands) != 1 || resp.Commands[0].Text != "Пора ужинать" {
		t.Fatalf("команды: %+v", resp.Commands)
	}
	req.Results = []protocol.CommandResult{{ID: resp.Commands[0].ID}}
	if resp, _ = api.Sync(ctx, req); len(resp.Commands) != 0 {
		t.Error("выполненная команда выдана повторно")
	}
	req.Results = nil
	if _, page = f.get("/devices/" + dev.DeviceID); !strings.Contains(page, "выполнено") {
		t.Error("панель не показывает доставку")
	}

	// Обновление предлагается, скачивается, а отменённое больше не предлагается.
	f.publish("0.2.0")
	if resp, _ = api.Sync(ctx, req); resp.Update == nil {
		t.Fatal("обновление не предложено")
	}
	body, err := api.Download(ctx, "0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(body)
	body.Close()
	if string(b) != "agent 0.2.0" {
		t.Errorf("скачано %q", b)
	}
	req.Blocked = []string{"0.2.0"}
	if resp, _ = api.Sync(ctx, req); resp.Update != nil {
		t.Error("предложено заблокированное обновление")
	}
	if _, page = f.get("/journal"); !strings.Contains(page, "отменено: 0.2.0") {
		t.Error("отката нет в журнале")
	}

	f.post("/devices/"+dev.DeviceID+"/delete", nil)
	if _, err := api.Sync(ctx, req); err == nil {
		t.Error("удалённое устройство всё ещё принимается")
	}
}

func TestStaleCommandsAreNotDelivered(t *testing.T) {
	t.Parallel()
	f := setup(t)
	code, _ := f.store.NewEnrollCode("ПК")
	id, _, err := f.store.Enroll(code, "PC")
	if err != nil {
		t.Fatal(err)
	}
	f.store.AddCommand(id, protocol.Command{Type: protocol.CommandMessage, Text: "вчерашнее"})
	f.skew.Store(int64(2 * time.Hour))
	if c, err := f.store.PendingCommands(id); err != nil || len(c) != 0 {
		t.Errorf("выдано %+v, %v", c, err)
	}
	if _, _, err := f.store.Enroll(code, "PC"); err == nil {
		t.Error("код использован повторно")
	}
}

func TestAccessControl(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.publish("0.1.0")
	for _, path := range []string{"/", "/journal", "/journal/events.csv", "/journal/time.csv", "/devices/x", "/devices/x/delete", "/settings"} {
		if _, page := f.get(path); !strings.Contains(page, `action="/login"`) {
			t.Errorf("%s открыт без входа", path)
		}
	}
	for _, token := range []string{"", "wrong"} {
		if _, err := (client.Client{Server: f.url, Token: token}).Download(context.Background(), "0.1.0"); err == nil {
			t.Errorf("релиз отдан с токеном %q", token)
		}
	}
	f.login(password)
	req, _ := http.NewRequest("POST", f.url+"/devices", strings.NewReader("name=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := f.read(f.browser.Do(req)); code != http.StatusForbidden {
		t.Errorf("запрос с чужого сайта: код %d", code)
	}
}

// По http://IP браузер не шлёт Sec-Fetch-Site, и защита сверяет Origin с адресом панели.
// С политикой no-referrer браузер прислал бы Origin: null, и войти было бы нельзя.
func TestLoginByAddress(t *testing.T) {
	t.Parallel()
	f := setup(t)
	resp, err := f.browser.Get(f.url + "/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if p := resp.Header.Get("Referrer-Policy"); p != "same-origin" {
		t.Errorf("Referrer-Policy: %q", p)
	}
	for origin, want := range map[string]int{f.url: http.StatusOK, "null": http.StatusForbidden, "http://evil.example": http.StatusForbidden} {
		req, _ := http.NewRequest("POST", f.url+"/login", strings.NewReader("password="+password))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		if code, _ := f.read(f.browser.Do(req)); code != want {
			t.Errorf("вход с Origin %q: код %d, нужен %d", origin, code, want)
		}
	}
}

func TestLoginLockout(t *testing.T) {
	t.Parallel()
	f := setup(t)
	for range maxFailures {
		if code, _ := f.login("nope"); code != http.StatusUnauthorized {
			t.Fatalf("код %d", code)
		}
	}
	if code, _ := f.login(password); code != http.StatusTooManyRequests {
		t.Errorf("после %d ошибок код %d", maxFailures, code)
	}
	f.skew.Store(int64(lockout + time.Second))
	if code, page := f.login(password); code != http.StatusOK || !strings.Contains(page, "Компьютеры") {
		t.Errorf("после паузы вход не работает: %d", code)
	}
}

func TestSessionExpiresWhenIdle(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.login(password)
	open := func(background bool) bool {
		req, _ := http.NewRequest("GET", f.url+"/", nil)
		if background {
			req.Header.Set("X-Background", "1")
		}
		_, page := f.read(f.browser.Do(req))
		return !strings.Contains(page, `action="/login"`)
	}
	f.skew.Store(int64(10 * time.Minute))
	if !open(false) {
		t.Fatal("сессия закрылась раньше времени")
	}
	f.skew.Store(int64(20 * time.Minute))
	if !open(true) {
		t.Fatal("действие не продлило сессию")
	}
	f.skew.Store(int64(26 * time.Minute))
	if open(false) {
		t.Error("фоновое обновление продлило сессию")
	}
}
