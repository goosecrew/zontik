package server

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

func TestPasswordInPanel(t *testing.T) {
	t.Parallel()
	if !canSeal {
		t.Skip("показ пароля работает только под Windows")
	}
	f := setup(t)
	show := func(what string) string {
		t.Helper()
		_, page := f.post("/settings/show", url.Values{"what": {what}})
		return page
	}
	f.login(password)
	if page := show("password"); !strings.Contains(page, "<code>"+password+"</code>") {
		t.Error("пароль не показан")
	}
	if _, page := f.get("/settings"); strings.Contains(page, password) {
		t.Error("пароль виден без нажатия «Показать»")
	}
	if c, _ := f.post("/settings/show", url.Values{"what": {"другое"}}); c != http.StatusBadRequest {
		t.Errorf("непонятный показ: код %d", c)
	}

	// Пароль задан старой версией: сервер запоминает его при следующем входе.
	if _, err := f.store.db.Exec(`DELETE FROM settings WHERE key = 'password_view'`); err != nil {
		t.Fatal(err)
	}
	if page := show("password"); strings.Contains(page, password) || !strings.Contains(page, "войдите снова") {
		t.Error("нет объяснения, почему пароль не показан")
	}
	f.login(password)
	if page := show("password"); !strings.Contains(page, "<code>"+password+"</code>") {
		t.Error("после входа пароль не показан")
	}

	const next = "новый пароль 42"
	for name, c := range map[string]struct {
		form url.Values
		code int
	}{
		"неверный текущий": {url.Values{"current": {"nope"}, "new": {next}, "again": {next}}, http.StatusForbidden},
		"повтор не совпал": {url.Values{"current": {password}, "new": {next}, "again": {next + "!"}}, http.StatusBadRequest},
		"короткий":         {url.Values{"current": {password}, "new": {"12345"}, "again": {"12345"}}, http.StatusBadRequest},
	} {
		if code, page := f.post("/settings/password", c.form); code != c.code || !strings.Contains(page, `class="error"`) {
			t.Errorf("%s: код %d", name, code)
		}
	}
	if !f.store.CheckPassword(password) {
		t.Fatal("пароль сменился после отказа")
	}
	code, page := f.post("/settings/password", url.Values{"current": {password}, "new": {next}, "again": {next}})
	if code != http.StatusOK || !strings.Contains(page, "Пароль изменён") {
		t.Fatalf("смена пароля: код %d", code)
	}
	if !f.store.CheckPassword(next) || f.store.CheckPassword(password) {
		t.Error("пароль не сменился")
	}
	// Тот, кто менял, остаётся в панели и видит уже новый пароль.
	if page := show("password"); !strings.Contains(page, "<code>"+next+"</code>") {
		t.Error("после смены показан не тот пароль или сеанс закрыт")
	}
	_, journal := f.get("/journal")
	for _, want := range []string{"Пароль панели показан в панели", "Пароль панели изменён", "текущий пароль введён неверно"} {
		if !strings.Contains(journal, want) {
			t.Errorf("в журнале нет «%s»", want)
		}
	}
}

func TestPasswordChangeIsRateLimited(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.login(password)
	wrong := url.Values{"current": {"nope"}, "new": {"123456"}, "again": {"123456"}}
	for range maxFailures {
		f.post("/settings/password", wrong)
	}
	if c, _ := f.post("/settings/password", url.Values{"current": {password}, "new": {"123456"}, "again": {"123456"}}); c != http.StatusTooManyRequests {
		t.Errorf("после %d ошибок код %d", maxFailures, c)
	}
	if !f.store.CheckPassword(password) {
		t.Error("пароль сменён во время паузы")
	}
}

func TestChildCodeInPanel(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.login(password)
	if _, page := f.get("/"); !strings.Contains(page, "Родительский код ещё не задан") {
		t.Error("главная не напоминает про код")
	}
	if _, page := f.get("/settings"); strings.Contains(page, "Показать код") {
		t.Error("кода нет, а показать предлагают")
	}
	if c, page := f.post("/code", url.Values{"code": {"123"}}); c != http.StatusBadRequest || !strings.Contains(page, `class="error"`) {
		t.Errorf("короткий код: %d", c)
	}
	if c, page := f.post("/code", url.Values{"code": {"246810"}}); c != http.StatusOK || !strings.Contains(page, "Код сохранён") || strings.Contains(page, "246810") {
		t.Errorf("код не сохранён или сразу показан: %d", c)
	}
	if _, page := f.get("/"); strings.Contains(page, "ещё не задан") {
		t.Error("главная всё ещё просит задать код")
	}
	if !canSeal {
		return
	}
	if _, page := f.post("/settings/show", url.Values{"what": {"code"}}); !strings.Contains(page, "<code>246810</code>") {
		t.Error("код не показан")
	}
}

func TestOneTimeCodes(t *testing.T) {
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
	sync := func(used ...protocol.UsedVoucher) []protocol.Voucher {
		t.Helper()
		resp, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.2.0", OS: "windows", Arch: "amd64", Used: used,
			Users: []protocol.UserReport{{SID: sid, Name: "Петя", State: rules.Allowed, RemainingSeconds: -1}}})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Vouchers == nil {
			t.Fatal("сервер ничего не сказал про коды")
		}
		return resp.Vouchers
	}
	base := "/devices/" + id + "/users/" + sid
	pin := regexp.MustCompile(`class="pin">(\d{3}) (\d{3})<`)
	page := func() string { _, p := f.get("/devices/" + id); return p }

	sync()
	if c, _ := f.post(base+"/vouchers", url.Values{"minutes": {"30"}}); c != http.StatusConflict {
		t.Errorf("код без контроля: %d", c)
	}
	f.post(base+"/settings", url.Values{"managed": {"1"}})
	for _, bad := range []string{"", "0", "721", "x"} {
		if c, _ := f.post(base+"/vouchers", url.Values{"minutes": {bad}}); c != http.StatusBadRequest {
			t.Errorf("код на %q минут: %d", bad, c)
		}
	}
	if c, _ := f.post(base+"/vouchers", url.Values{"minutes": {"30"}, "path": {`C:\Games\none.exe`}}); c != http.StatusNotFound {
		t.Errorf("код для программы без ограничений: %d", c)
	}

	if c, _ := f.post(base+"/vouchers", url.Values{"minutes": {"45"}, "ttl": {"60"}}); c != http.StatusOK {
		t.Fatalf("код не создан: %d", c)
	}
	m := pin.FindStringSubmatch(page())
	if m == nil || !strings.Contains(page(), "45 мин, компьютер") || !strings.Contains(page(), "заработает, когда компьютер выйдет на связь") {
		t.Fatalf("кода нет на странице: %s", page()[strings.Index(page(), "Одноразовый код"):][:1500])
	}
	got := sync()
	if len(got) != 1 || got[0].SID != sid || got[0].Minutes != 45 || got[0].App != "" || protocol.VoucherHash(got[0].Salt, m[1]+m[2]) != got[0].Hash {
		t.Fatalf("агент получил %+v", got)
	}
	if left := time.Until(time.Unix(got[0].Expires, 0)); left < 59*time.Minute || left > time.Hour {
		t.Errorf("код действует %v", left)
	}
	if p := page(); !strings.Contains(p, "действует до") || strings.Contains(p, "выйдет на связь") {
		t.Error("панель не видит, что код доставлен")
	}

	// Код ввели на компьютере: агент сообщает, сервер больше его не присылает и не хранит.
	if left := sync(protocol.UsedVoucher{ID: got[0].ID, Time: time.Now().Unix()}); len(left) != 0 {
		t.Errorf("использованный код прислан снова: %+v", left)
	}
	if p := page(); pin.MatchString(p) || !strings.Contains(p, "использован в") {
		t.Error("панель не показывает, что код использован")
	}
	var stored string
	if err := f.store.db.QueryRow(`SELECT code FROM vouchers WHERE id = ?`, got[0].ID).Scan(&stored); err != nil || stored != "" {
		t.Errorf("код остался в базе: %q, %v", stored, err)
	}

	// Отменённый код до компьютера больше не доходит.
	f.post(base+"/vouchers", url.Values{"minutes": {"10"}, "ttl": {"15"}})
	got = sync()
	if len(got) != 1 {
		t.Fatalf("второй код: %+v", got)
	}
	f.post(base+"/vouchers/cancel", url.Values{"id": {strings.TrimSpace(regexp.MustCompile(`name="id" value="(\d+)"`).FindStringSubmatch(page())[1])}})
	if left := sync(); len(left) != 0 {
		t.Errorf("отменённый код прислан: %+v", left)
	}

	// Истёкший код агент ещё получает, чтобы объяснить ребёнку, почему он не подошёл.
	f.post(base+"/vouchers", url.Values{"minutes": {"10"}, "ttl": {"15"}})
	f.skew.Store(int64(20 * time.Minute))
	f.login(password)
	if got = sync(); len(got) != 1 || got[0].Expires > f.store.now().Unix() {
		t.Errorf("истёкший код: %+v", got)
	}
	if p := page(); pin.MatchString(p) || !strings.Contains(p, "срок истёк") {
		t.Error("панель показывает истёкший код как действующий")
	}

	for range maxVouchers {
		f.post(base+"/vouchers", url.Values{"minutes": {"5"}})
	}
	if c, _ := f.post(base+"/vouchers", url.Values{"minutes": {"5"}}); c != http.StatusConflict {
		t.Errorf("лишний код: %d", c)
	}
	_, journal := f.get("/journal")
	for _, want := range []string{"создан одноразовый код на 45 мин", "одноразовый код отменён"} {
		if !strings.Contains(journal, want) {
			t.Errorf("в журнале нет «%s»", want)
		}
	}
}

func TestDeleteAsksFirst(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.login(password)
	enroll, _ := f.store.NewEnrollCode("Компьютер Пети")
	id, _, err := f.store.Enroll(enroll, "PC")
	if err != nil {
		t.Fatal(err)
	}
	_, page := f.get("/devices/" + id)
	if !strings.Contains(page, `href="/devices/`+id+`/delete"`) || strings.Contains(page, `action="/devices/`+id+`/delete"`) {
		t.Error("со страницы компьютера удаление идёт без вопроса")
	}
	code, page := f.get("/devices/" + id + "/delete")
	if code != http.StatusOK || !strings.Contains(page, "Компьютер Пети") || !strings.Contains(page, "Да, удалить") || !strings.Contains(page, "Отмена") {
		t.Errorf("страница подтверждения: код %d", code)
	}
	if _, err := f.store.Device(id); err != nil {
		t.Fatal("компьютер удалён одним вопросом")
	}
	f.post("/devices/"+id+"/delete", nil)
	if _, err := f.store.Device(id); err == nil {
		t.Error("компьютер не удалён после подтверждения")
	}
	if c, _ := f.get("/devices/" + id + "/delete"); c != http.StatusNotFound {
		t.Errorf("подтверждение для удалённого: %d", c)
	}
}

func TestPowerAndLastSeen(t *testing.T) {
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
	now := f.store.now()
	day := now.Format(time.DateOnly)
	report := protocol.UserReport{SID: sid, Name: "Петя", Present: true}
	sync := func(p *protocol.PowerReport) {
		t.Helper()
		_, err := api.Sync(ctx, protocol.SyncRequest{Version: "0.2.0", OS: "windows", Arch: "amd64", Power: p, Users: []protocol.UserReport{report},
			Days: []protocol.DayReport{{SID: sid, Day: day, ActiveSeconds: 600}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	page := func() string { _, p := f.get("/devices/" + id); return p }

	// Старый агент о работе компьютера не сообщает: строк об этом нет.
	sync(nil)
	if p := page(); strings.Contains(p, "Включён") || strings.Contains(p, "Сегодня работал") || strings.Contains(p, "не на связи с") {
		t.Error("страница показывает то, чего не знает")
	}
	sync(&protocol.PowerReport{Since: now.Add(-2*time.Hour - 10*time.Minute).Unix(), Days: []protocol.PowerDay{
		{Day: now.AddDate(0, 0, -1).Format(time.DateOnly), Seconds: 100, Final: true}, {Day: "9999-01-01", Seconds: 5}, {Day: "мусор", Seconds: 5}, {Day: day, Seconds: 5400}}})
	p := page()
	for _, want := range []string{"<dt>Включён</dt>", "уже 2 ч 10 мин", "<dt>Сегодня работал</dt><dd>1 ч 30 мин</dd>", "сейчас за компьютером"} {
		if !strings.Contains(p, want) {
			t.Errorf("на странице нет %q", want)
		}
	}
	if _, j := f.get("/journal?period=day"); !strings.Contains(j, "Компьютер был включён 1 ч 30 мин") {
		t.Error("в журнале нет работы компьютера")
	}
	if _, csv := f.get("/journal/time.csv?period=day"); !strings.Contains(csv, "Компьютер включён;;1:30:00") {
		t.Errorf("в CSV нет работы компьютера:\n%s", csv)
	}
	var n int
	if err := f.store.db.QueryRow(`SELECT count(*) FROM power_days`).Scan(&n); err != nil || n != 2 {
		t.Errorf("дней в базе: %d, %v", n, err)
	}

	// Ребёнок отошёл, потом компьютер выключили.
	report.Present = false
	f.skew.Store(int64(30 * time.Minute))
	f.login(password)
	sync(&protocol.PowerReport{Since: now.Add(-2 * time.Hour).Unix(), Days: []protocol.PowerDay{{Day: day, Seconds: 7200}}})
	if p := page(); !strings.Contains(p, "был за компьютером 30 мин назад") {
		t.Error("не видно, когда ребёнок был за компьютером")
	}
	f.skew.Store(int64(3 * time.Hour))
	f.login(password)
	p = page()
	if !strings.Contains(p, "Компьютер не на связи с") || strings.Contains(p, "<dt>Включён</dt>") {
		t.Error("выключенный компьютер показан включённым")
	}
}
