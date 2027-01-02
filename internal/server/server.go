// Package server содержит API для агентов и веб-панель родителя.
package server

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/version"
)

//go:embed templates static
var assets embed.FS

const (
	cookieName  = "zontik_session"
	maxFailures = 5
	lockout     = 5 * time.Minute
)

type Server struct {
	store    *Store
	releases Releases
	baseURL  string
	secure   bool
	pages    map[string]*template.Template

	loginMu     sync.Mutex
	failures    int
	lockedUntil time.Time
}

func New(store *Store, releases Releases, baseURL string) (*Server, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("адрес панели должен начинаться с http:// или https://")
	}
	s := &Server{store: store, releases: releases, baseURL: strings.TrimRight(baseURL, "/"), secure: u.Scheme == "https", pages: map[string]*template.Template{}}
	funcs := template.FuncMap{"ago": s.ago, "online": s.online, "date": func(t int64) string { return time.Unix(t, 0).Format("02.01.2006 15:04:05") }, "status": s.status, "span": span,
		"voucherText": s.voucherText, "voucherLive": s.voucherLive, "powerSince": s.powerSince, "powerToday": s.powerToday, "offlineSince": s.offlineSince,
		"oldAgent": func(d Device) bool { return d.Version != "" && version.Newer(voucherAgent, d.Version) }}
	for _, p := range []string{"login", "index", "device", "journal", "settings", "delete"} {
		t, err := template.New("").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+p+".html")
		if err != nil {
			return nil, err
		}
		s.pages[p] = t
	}
	return s, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/agent/enroll", s.enroll)
	mux.HandleFunc("POST /api/agent/sync", s.device(s.sync))
	mux.HandleFunc("GET /api/agent/releases/{version}", s.device(s.download))

	mux.Handle("GET /static/", http.FileServerFS(assets))
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.admin(s.logout))
	mux.HandleFunc("GET /{$}", s.admin(s.index))
	mux.HandleFunc("GET /journal", s.admin(s.journal))
	mux.HandleFunc("GET /journal/events.csv", s.admin(s.eventsCSV))
	mux.HandleFunc("GET /journal/time.csv", s.admin(s.timeCSV))
	mux.HandleFunc("POST /journal/keep", s.admin(s.saveKeepDays))
	mux.HandleFunc("GET /settings", s.admin(s.settings))
	mux.HandleFunc("POST /settings/password", s.admin(s.changePassword))
	mux.HandleFunc("POST /settings/show", s.admin(s.showSecret))
	mux.HandleFunc("POST /devices", s.admin(s.addDevice))
	mux.HandleFunc("POST /code", s.admin(s.setChildCode))
	mux.HandleFunc("GET /devices/{id}", s.admin(s.devicePage))
	mux.HandleFunc("POST /devices/{id}/message", s.admin(s.sendMessage))
	mux.HandleFunc("GET /devices/{id}/delete", s.admin(s.deletePage))
	mux.HandleFunc("POST /devices/{id}/delete", s.admin(s.deleteDevice))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/vouchers", s.admin(s.newVoucher))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/vouchers/cancel", s.admin(s.cancelVoucher))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/settings", s.admin(s.saveSettings))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/extend", s.admin(s.extend))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/lock", s.admin(s.lock))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/apps", s.admin(s.saveApp))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/apps/delete", s.admin(s.deleteApp))
	mux.HandleFunc("POST /devices/{id}/users/{sid}/apps/extend", s.admin(s.extendApp))

	// Защита от CSRF: чужой сайт не сможет отправить форму от имени родителя.
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		// Не no-referrer: с ним браузер шлёт Origin: null, и по http://IP защита выше не пускает даже своих.
		h.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		protected.ServeHTTP(w, r)
	})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	slog.Error("ошибка обработки запроса", "error", err)
	http.Error(w, "внутренняя ошибка", http.StatusInternalServerError)
}

func (s *Server) event(source, device, text string) {
	if err := s.store.Log(source, device, text); err != nil {
		slog.Error("не удалось записать в журнал", "error", err)
	}
}

func (s *Server) render(w http.ResponseWriter, code int, page string, data any) {
	var b bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&b, "layout", data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	b.WriteTo(w)
}

// --- вход

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil || !s.store.UseSession(c.Value, r.Header.Get("X-Background") == "") {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

type loginData struct {
	Anonymous, NoPassword bool
	Error                 string
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, http.StatusOK, "login", loginData{Anonymous: true, NoPassword: !s.store.HasPassword()})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	password := r.FormValue("password")

	// Попытки идут строго по одной, поэтому параллельный перебор не поможет.
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	now := s.store.now()
	if now.Before(s.lockedUntil) {
		s.render(w, http.StatusTooManyRequests, "login", loginData{Anonymous: true, Error: "Слишком много попыток. Подождите 5 минут."})
		return
	}
	if !s.store.CheckPassword(password) {
		s.event("веб", "", "Неверный пароль")
		if s.failures++; s.failures >= maxFailures {
			s.failures, s.lockedUntil = 0, now.Add(lockout)
			s.event("веб", "", "Вход закрыт на 5 минут")
		}
		s.render(w, http.StatusUnauthorized, "login", loginData{Anonymous: true, NoPassword: !s.store.HasPassword(), Error: "Неверный пароль"})
		return
	}
	s.failures = 0
	s.store.RememberPassword(password)
	token, err := s.store.NewSession()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", "", "Вход в панель")
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.store.EndSession(c.Value)
		s.event("веб", "", "Выход из панели")
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// --- страницы

type indexData struct {
	Anonymous                   bool
	Devices                     []Device
	Latest, Code, Name, BaseURL string
	HasChildCode                bool
	// Insecure: без ключа -insecure установщик откажется работать по http://.
	Insecure bool
}

func (s *Server) indexWith(w http.ResponseWriter, code, name string) {
	devices, err := s.store.Devices()
	if err != nil {
		s.fail(w, err)
		return
	}
	codeHash, err := s.store.ChildCodeHash()
	if err != nil {
		s.fail(w, err)
		return
	}
	_, latest, _ := s.releases.Latest("windows", "amd64", nil)
	s.render(w, http.StatusOK, "index", indexData{Devices: devices, Latest: latest, Code: code, Name: name, BaseURL: s.baseURL, HasChildCode: codeHash != "", Insecure: !s.secure})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) { s.indexWith(w, "", "") }

func (s *Server) addDevice(w http.ResponseWriter, r *http.Request) {
	name := clip(strings.TrimSpace(r.FormValue("name")), 60)
	if name == "" {
		http.Error(w, "укажите название", http.StatusBadRequest)
		return
	}
	code, err := s.store.NewEnrollCode(name)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", name, "Создан код подключения")
	s.indexWith(w, code, name)
}

func (s *Server) setChildCode(w http.ResponseWriter, r *http.Request) {
	code := r.FormValue("code")
	if len([]rune(code)) < minPassword || len(code) > 64 { // bcrypt принимает не больше 72 байт
		s.settingsWith(w, http.StatusBadRequest, settingsData{Where: "code", Error: "Код должен быть не короче 6 символов и не длиннее 64 байт."})
		return
	}
	if err := s.store.SetChildCode(code); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", "", "Родительский код изменён")
	s.settingsWith(w, http.StatusOK, settingsData{Where: "code", Done: "Код сохранён. Компьютеры узнают о нём примерно за 10 секунд."})
}

func (s *Server) findDevice(w http.ResponseWriter, r *http.Request) (Device, bool) {
	d, err := s.store.Device(r.PathValue("id"))
	if errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return d, false
	}
	if err != nil {
		s.fail(w, err)
		return d, false
	}
	return d, true
}

func (s *Server) devicePage(w http.ResponseWriter, r *http.Request) {
	d, ok := s.findDevice(w, r)
	if !ok {
		return
	}
	commands, err := s.store.RecentCommands(d.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	users, err := s.store.Users(d.ID)
	if err == nil {
		err = s.fillApps(d.ID, users)
	}
	if err == nil {
		err = s.fillLocks(d.ID, users)
	}
	if err == nil {
		err = s.fillVouchers(d.ID, users)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, http.StatusOK, "device", struct {
		Anonymous bool
		Device    Device
		Users     []User
		Commands  []Command
		NoApp     UserApp // пустая форма для новой программы
	}{false, d, users, commands, UserApp{}})
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) {
	d, ok := s.findDevice(w, r)
	if !ok {
		return
	}
	text := clip(strings.TrimSpace(r.FormValue("text")), 500)
	if text != "" {
		if err := s.store.AddCommand(d.ID, protocol.Command{Type: protocol.CommandMessage, Text: text}); err != nil {
			s.fail(w, err)
			return
		}
		s.event("веб", d.Name, "Отправлено сообщение")
	}
	http.Redirect(w, r, "/devices/"+d.ID, http.StatusSeeOther)
}

// deletePage переспрашивает, прежде чем удалить компьютер: это нельзя отменить.
func (s *Server) deletePage(w http.ResponseWriter, r *http.Request) {
	d, ok := s.findDevice(w, r)
	if !ok {
		return
	}
	s.render(w, http.StatusOK, "delete", struct {
		Anonymous bool
		Device    Device
	}{false, d})
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	d, ok := s.findDevice(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteDevice(d.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, "Компьютер удалён из панели")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- функции шаблонов

func (s *Server) online(d Device) bool {
	return s.store.now().Unix()-d.LastSeen < 4*pollSeconds
}

// voucherAgent: с этой версии агент понимает одноразовые коды.
const voucherAgent = "0.2.0"

// powerSince: с какого времени компьютер включён. Пусто, если неизвестно.
func (s *Server) powerSince(d Device) string {
	if d.PowerSince == 0 || !s.online(d) {
		return ""
	}
	now := s.store.now()
	return "с " + s.clock(d.PowerSince) + ", уже " + span(max(now.Unix()-d.PowerSince, 0))
}

// powerToday: сколько компьютер проработал сегодня. Пусто, если агент об этом
// ещё не сообщал.
func (s *Server) powerToday(d Device) string {
	now := s.store.now()
	switch {
	case d.PowerDay == "":
		return ""
	case s.online(d), d.PowerDay == now.Format(time.DateOnly), d.PowerDay == rules.DayKey(now, defaultReset):
		return span(d.PowerToday)
	}
	return "сегодня не включался"
}

// offlineSince: с какого времени компьютера не слышно. Пусто, если он на связи
// или ещё ни разу не выходил на неё.
func (s *Server) offlineSince(d Device) string {
	if d.LastSeen == 0 || s.online(d) {
		return ""
	}
	return s.clock(d.LastSeen)
}

func (s *Server) ago(t int64) string {
	if t == 0 {
		return "ещё не выходил на связь"
	}
	d := s.store.now().Sub(time.Unix(t, 0))
	switch {
	case d < time.Minute:
		return "только что"
	case d < time.Hour:
		return fmt.Sprintf("%d мин назад", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d ч назад", int(d.Hours()))
	default:
		return time.Unix(t, 0).Format("02.01.2006 15:04")
	}
}

func (s *Server) status(c Command) string {
	switch {
	case c.Error != "":
		return "ошибка: " + c.Error
	case c.FinishedAt != 0:
		return "выполнено"
	case !keeps(c.Type) && s.store.now().Unix()-c.CreatedAt > int64(commandTTL.Seconds()):
		return "не выполнено: компьютер был выключен"
	default:
		return "ждёт компьютера"
	}
}
