// Package desktop управляет окнами на экране ребёнка: запускает zontik-ui в его
// сеансе, передаёт состояние и принимает родительский код.
//
// Обмен идёт строками JSON. Окна ничего не решают: код проверяет агент, а время
// считается одинаково, запущены они или нет.
package desktop

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
	"github.com/goosecrew/zontik/internal/timekeeper"
)

const (
	idleAfter = 5 * time.Minute
	// idleFresh: старым данным о простое не верим, иначе зависшие окна
	// остановили бы учёт времени.
	idleFresh  = 10 * time.Second
	maxBackoff = 30 * time.Second
	// settled: проработавшие столько окна считаются исправными.
	settled = time.Minute
	// reportAfter: об одной-двух неудачах не сообщаем, они бывают при выходе из
	// Windows, когда сеанс уже закрывается.
	reportAfter = 3
)

// Launcher запускает окна в сеансе и возвращает канал связи с ними. Закрытие
// канала завершает и сами окна.
type Launcher func(session.Session) (io.ReadWriteCloser, error)

type message struct {
	Type      string      `json:"type"`
	State     rules.State `json:"state,omitempty"`
	Remaining int64       `json:"remaining,omitempty"`
	Opens     string      `json:"opens,omitempty"`
	HasCode   bool        `json:"has_code,omitempty"`
	Minutes   int         `json:"minutes,omitempty"`
	OK        bool        `json:"ok,omitempty"`
	Error     string      `json:"error,omitempty"`
	// Apps: ограниченные программы, их можно продлить. Hide: закрытые сейчас, их
	// окна надо сворачивать.
	Apps []appItem `json:"apps,omitempty"`
	Hide []string  `json:"hide,omitempty"`
	// App и Name: о какой программе речь в app_warn и block.
	App  string `json:"app,omitempty"`
	Name string `json:"name,omitempty"`
}

type appItem struct {
	Path  string      `json:"path"`
	Name  string      `json:"name"`
	State rules.State `json:"state"`
	// Limit: можно прибавить к дневному лимиту.
	Limit bool `json:"limit,omitempty"`
}

type request struct {
	Type    string `json:"type"`
	Seconds int    `json:"seconds"`
	Code    string `json:"code"`
	// App: программа на переднем плане или та, которую продлевают.
	App  string `json:"app"`
	Name string `json:"name"`
	rules.Grant
}

// screen: окна одного сеанса.
type screen struct {
	sid     string
	out     chan message // nil, пока окна не запущены
	conn    io.ReadWriteCloser
	started time.Time

	idle   time.Duration
	idleAt time.Time
	left   time.Duration // остаток при прошлой проверке, чтобы предупредить один раз

	app, appName string // программа на переднем плане, свежесть как у idle
	told         map[string]rules.State

	launching bool
	nextTry   time.Time
	backoff   time.Duration
	crashed   bool
	failures  int
}

type Manager struct {
	keeper *timekeeper.Keeper
	log    *slog.Logger
	launch Launcher

	mu      sync.Mutex
	closed  bool
	screens map[uint32]*screen
}

// New с launch == nil ничего не показывает.
func New(keeper *timekeeper.Keeper, log *slog.Logger, launch Launcher) *Manager {
	return &Manager{keeper: keeper, log: log, launch: launch, screens: map[uint32]*screen{}}
}

// Sessions дополняет список сеансов признаком простоя и активной программой.
func (m *Manager) Sessions(active func() ([]session.Session, error)) func() ([]session.Session, error) {
	return func() ([]session.Session, error) {
		list, err := active()
		m.markIdle(list, time.Now())
		return list, err
	}
}

func (m *Manager) markIdle(list []session.Session, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, s := range list {
		if sc := m.screens[s.ID]; sc != nil && sc.sid == s.SID && now.Sub(sc.idleAt) < idleFresh {
			list[i].Idle = sc.idle >= idleAfter
			list[i].App, list[i].AppName = sc.app, sc.appName
		}
	}
}

// Update вызывается раз в секунду: запускает и закрывает окна, шлёт состояние.
func (m *Manager) Update(now time.Time, list []session.Session) {
	if m.launch == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	for _, s := range list {
		sc := m.screens[s.ID]
		view, managed := m.keeper.View(s.SID, now)
		if sc != nil && (!managed || sc.sid != s.SID) {
			sc.close()
			delete(m.screens, s.ID)
			sc = nil
		}
		if !managed {
			continue
		}
		if sc == nil {
			sc = &screen{sid: s.SID, left: rules.Unlimited, told: map[string]rules.State{}}
			m.screens[s.ID] = sc
		}
		if sc.out == nil {
			if !sc.launching && !now.Before(sc.nextTry) {
				sc.launching = true
				go m.start(s, sc)
			}
			continue
		}
		msg := message{Type: "state", State: view.State, Remaining: -1, HasCode: view.HasCode}
		if view.Remaining != rules.Unlimited {
			msg.Remaining = int64(view.Remaining / time.Second)
		}
		if view.State.Blocked() && !view.Opens.IsZero() {
			msg.Opens = opensText(now, view.Opens)
		}
		for _, a := range view.Apps {
			msg.Apps = append(msg.Apps, appItem{a.Path, a.Name, a.State, a.Limit})
			if a.State.Blocked() {
				msg.Hide = append(msg.Hide, a.Path)
			}
		}
		sc.send(msg)
		if rules.Warn(sc.left, view.Remaining) {
			sc.send(message{Type: "warn", Minutes: wholeMinutes(view.Remaining)})
		}
		sc.left = view.Remaining
		sc.checkApp(view, now)
	}
}

// checkApp предупреждает о конце времени программы на переднем плане и велит
// закрыть её, когда время вышло. Общая блокировка важнее.
func (sc *screen) checkApp(view timekeeper.View, now time.Time) {
	if view.State.Blocked() || sc.app == "" || now.Sub(sc.idleAt) >= idleFresh {
		return
	}
	key := rules.AppKey(sc.app)
	for _, a := range view.Apps {
		if a.Key != key {
			continue
		}
		if a.State.Blocked() {
			msg := message{Type: "block", App: sc.app, Name: a.Name, State: a.State, HasCode: view.HasCode}
			if !a.Opens.IsZero() {
				msg.Opens = opensText(now, a.Opens)
			}
			sc.send(msg)
			delete(sc.told, key)
			return
		}
		if a.State == rules.Grace || (a.Remaining != rules.Unlimited && a.Remaining <= rules.AppWarning) {
			if sc.told[key] != a.State {
				sc.send(message{Type: "app_warn", Name: a.Name, State: a.State, Minutes: wholeMinutes(a.Remaining)})
			}
			sc.told[key] = a.State
		} else {
			delete(sc.told, key)
		}
		return
	}
}

func wholeMinutes(d time.Duration) int { return int((d + time.Minute - 1) / time.Minute) }

func opensText(now, t time.Time) string {
	y, mo, d := now.Date()
	switch midnight := time.Date(y, mo, d+1, 0, 0, 0, 0, now.Location()); {
	case t.Before(midnight):
		return "сегодня в " + t.Format("15:04")
	default:
		return "завтра в " + t.Format("15:04")
	}
}

// send не ждёт: если окна не читают сообщения, они зависли, и их пора перезапустить.
func (sc *screen) send(msg message) {
	if sc.out == nil {
		return
	}
	select {
	case sc.out <- msg:
	default:
		sc.conn.Close()
	}
}

func (sc *screen) close() {
	if sc.out != nil {
		close(sc.out)
		sc.out = nil
		sc.conn.Close()
	}
}

func (m *Manager) start(s session.Session, sc *screen) {
	conn, err := m.launch(s)
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	sc.launching = false
	if err != nil {
		m.log.Warn("не удалось запустить окна", "user", s.Name, "error", err)
		if sc.failures++; sc.failures == reportAfter {
			m.keeper.Event(now, s.Name+": не удалось показать окна Zontik, блокировка не работает")
		}
		sc.retry(now)
		return
	}
	if m.closed || m.screens[s.ID] != sc {
		conn.Close()
		return
	}
	if sc.crashed {
		m.keeper.Event(now, s.Name+": окна Zontik закрылись и запущены снова")
	}
	m.log.Info("окна запущены", "user", s.Name)
	sc.failures, sc.crashed = 0, false
	sc.conn, sc.started, sc.out = conn, now, make(chan message, 16)
	go write(conn, sc.out)
	go m.read(s, sc, conn, sc.out)
}

func (sc *screen) retry(now time.Time) {
	sc.backoff = min(max(sc.backoff*2, time.Second), maxBackoff)
	sc.nextTry = now.Add(sc.backoff)
}

func write(conn io.WriteCloser, out <-chan message) {
	enc := json.NewEncoder(conn)
	for msg := range out {
		if enc.Encode(msg) != nil {
			conn.Close() // чтение тоже закончится, и окна запустятся заново
			for range out {
			}
			return
		}
	}
}

func (m *Manager) read(s session.Session, sc *screen, conn io.ReadWriteCloser, out chan message) {
	in := bufio.NewScanner(conn)
	in.Buffer(nil, 16<<10)
	for in.Scan() {
		var r request
		if json.Unmarshal(in.Bytes(), &r) != nil {
			break
		}
		switch r.Type {
		case "idle":
			m.mu.Lock()
			now := time.Now()
			sc.idle, sc.idleAt = time.Duration(max(r.Seconds, 0))*time.Second, now
			changed := sc.app != r.App
			sc.app, sc.appName = r.App, r.Name
			if changed && sc.out == out {
				// Закрытую программу сворачиваем сразу, а не через секунду.
				if view, ok := m.keeper.View(s.SID, now); ok {
					sc.checkApp(view, now)
				}
			}
			m.mu.Unlock()
		case "code":
			// Кому продлить, определяет сеанс, а не сообщение.
			answer := message{Type: "result", OK: true}
			if err := m.keeper.UnlockWithCode(s.SID, r.Code, r.App, r.Grant, time.Now()); err != nil {
				answer.OK, answer.Error = false, err.Error()
			}
			m.mu.Lock()
			if sc.out == out {
				sc.send(answer)
			}
			m.mu.Unlock()
		}
	}
	conn.Close()

	m.mu.Lock()
	defer m.mu.Unlock()
	if sc.out != out {
		return // закрыли сами
	}
	now := time.Now()
	sc.close()
	sc.idleAt, sc.app, sc.crashed = time.Time{}, "", true
	if now.Sub(sc.started) > settled {
		sc.backoff = 0
	}
	sc.retry(now)
	m.log.Warn("окна закрылись", "user", s.Name)
}

// Close закрывает все окна и ждёт, пока их процессы завершатся: после агента
// зависшие окна закрыть будет некому.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	var conns []io.Closer
	for _, sc := range m.screens {
		if sc.out != nil {
			conns = append(conns, sc.conn)
		}
		sc.close()
	}
	m.mu.Unlock()
	for _, c := range conns {
		if w, ok := c.(interface{ Wait() }); ok {
			w.Wait()
		}
	}
}
