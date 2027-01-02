package server

import (
	"net/http"

	"github.com/goosecrew/zontik/internal/version"
)

// settingsData: страница «Настройки». Where говорит, к какому разделу относятся
// Error и Done: password, code.
type settingsData struct {
	Anonymous             bool
	HasChildCode          bool
	Keep, Max             int
	Version, URL, Latest  string
	Where, Error, Done    string
	Shown, Secret, NoShow string
}

func (s *Server) settingsWith(w http.ResponseWriter, code int, d settingsData) {
	hash, err := s.store.ChildCodeHash()
	if err != nil {
		s.fail(w, err)
		return
	}
	keep, err := s.store.KeepDays()
	if err != nil {
		s.fail(w, err)
		return
	}
	_, latest, _ := s.releases.Latest("windows", "amd64", nil)
	d.HasChildCode, d.Keep, d.Max = hash != "", keep, maxKeepDays
	d.Version, d.URL, d.Latest = version.Version, s.baseURL, latest
	s.render(w, code, "settings", d)
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	s.settingsWith(w, http.StatusOK, settingsData{})
}

// changePassword меняет пароль панели. Текущий пароль нужен, чтобы чужой человек
// с открытой панелью не забрал её себе.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	current, next, again := r.FormValue("current"), r.FormValue("new"), r.FormValue("again")
	fail := func(code int, text string) {
		s.settingsWith(w, code, settingsData{Where: "password", Error: text})
	}

	// Счётчик общий со входом: перебирать пароль через эту форму тоже нельзя.
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	now := s.store.now()
	switch {
	case now.Before(s.lockedUntil):
		fail(http.StatusTooManyRequests, "Слишком много попыток. Подождите 5 минут.")
		return
	case !s.store.CheckPassword(current):
		s.event("веб", "", "Смена пароля панели: текущий пароль введён неверно")
		if s.failures++; s.failures >= maxFailures {
			s.failures, s.lockedUntil = 0, now.Add(lockout)
			s.event("веб", "", "Вход закрыт на 5 минут")
		}
		fail(http.StatusForbidden, "Текущий пароль неверен.")
		return
	case next != again:
		fail(http.StatusBadRequest, "Новый пароль и его повтор не совпали.")
		return
	case len([]rune(next)) < minPassword || len(next) > 64: // bcrypt принимает не больше 72 байт
		fail(http.StatusBadRequest, "Пароль должен быть не короче 6 символов и не длиннее 64 байт.")
		return
	}
	s.failures = 0
	if err := s.store.SetPassword(next); err != nil {
		s.fail(w, err)
		return
	}
	// Смена пароля закрывает все сеансы, а этому человеку выходить незачем.
	token, err := s.store.NewSession()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", "", "Пароль панели изменён")
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode})
	s.settingsWith(w, http.StatusOK, settingsData{Where: "password", Done: "Пароль изменён. На других устройствах нужно войти заново."})
}

// showSecret показывает пароль панели или родительский код. Каждый показ
// остаётся в журнале.
func (s *Server) showSecret(w http.ResponseWriter, r *http.Request) {
	d := settingsData{Where: r.FormValue("what")}
	key, name := "password", "Пароль панели"
	switch d.Where {
	case "password":
	case "code":
		key, name = "child_code", "Родительский код"
	default:
		http.Error(w, "непонятно, что показать", http.StatusBadRequest)
		return
	}
	secret, ok := s.store.Secret(key)
	switch {
	case ok:
		d.Shown, d.Secret = d.Where, secret
		s.event("веб", "", name+" показан в панели")
	case !canSeal:
		d.NoShow = "Этот сервер работает не под Windows и показать его не может."
	case d.Where == "password":
		d.NoShow = "Пароль задан до обновления. Выйдите из панели и войдите снова: после этого его можно будет посмотреть."
	default:
		d.NoShow = "Код ещё не задан или задан до обновления. Задайте его ниже, и он появится здесь."
	}
	s.settingsWith(w, http.StatusOK, d)
}
