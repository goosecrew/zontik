// Package timekeeper ведёт учёт времени по пользователям и хранит его на диске.
package timekeeper

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
)

const (
	interval = time.Second
	// maxStep: если между замерами прошло больше, компьютер спал, и это время
	// никто за ним не сидел.
	maxStep = 5 * time.Second
	// saveEvery: столько учёта можно потерять, выдернув шнур из розетки.
	saveEvery = 15 * time.Second
)

type user struct {
	Name string `json:"name"`
	// Rules равны nil, пока родитель не включил контроль.
	Rules *rules.Settings `json:"rules,omitempty"`
	Usage rules.Usage     `json:"usage"`
	// AppRules: ограничения программ. Apps: учёт по всем программам, по rules.AppKey.
	AppRules []rules.App     `json:"app_rules,omitempty"`
	Apps     map[string]*app `json:"apps,omitempty"`

	// Idle: сколько за сегодня не трогали мышь и клавиатуру или держали экран
	// заблокированным. Past: завершённые дни, которых ещё нет на сервере.
	Idle time.Duration        `json:"idle,omitempty"`
	Past []protocol.DayReport `json:"past,omitempty"`
	// In: вошёл в Windows. Logon отличает один вход от другого, InAt: когда его
	// видели в последний раз.
	In    bool      `json:"in,omitempty"`
	Logon int64     `json:"logon,omitempty"`
	InAt  time.Time `json:"in_at,omitzero"`

	// Welcomed: подсказку про значок в трее уже показывали. Pinned: значок уже
	// выводили из-за стрелки на панель задач.
	Welcomed bool `json:"welcomed,omitempty"`
	Pinned   bool `json:"pinned,omitempty"`
	// Last: когда его в последний раз видели за компьютером.
	Last time.Time `json:"last,omitzero"`

	missing time.Time // с какого момента его не видно
	present bool
	state   rules.State
	app     string // ключ программы на переднем плане
}

type file struct {
	Users map[string]*user `json:"users"`
	// LastExtend: номер последнего продления или блокировки. Команда может прийти
	// дважды, а выполнить её нужно один раз.
	LastExtend int64 `json:"last_extend"`

	CodeHash  string    `json:"code_hash,omitempty"`
	CodeFails int       `json:"code_fails,omitempty"`
	CodeUntil time.Time `json:"code_until,omitzero"`

	Events    []protocol.AgentEvent `json:"events,omitempty"`
	LastEvent int64                 `json:"last_event,omitempty"`

	Power power `json:"power,omitzero"`
	// Vouchers: одноразовые коды с сервера. Used: уже введённые, о которых сервер
	// ещё не знает.
	Vouchers []protocol.Voucher     `json:"vouchers,omitempty"`
	Used     []protocol.UsedVoucher `json:"used,omitempty"`

	// Running остаётся на диске, если агент завершили силой. Host: процесс службы,
	// из которой он запущен.
	Running bool `json:"running,omitempty"`
	Host    int  `json:"host,omitempty"`
}

type Keeper struct {
	path string
	log  *slog.Logger

	codeMu   sync.Mutex
	mu       sync.Mutex
	data     file
	lastTick time.Time
	lastSave time.Time
	host     int
	started  bool
	link     string // что не так со связью с сервером, пусто: всё в порядке
}

// Open читает сохранённый учёт. Повреждённый файл не должен оставить компьютер
// вообще без агента, поэтому в таком случае учёт начинается заново.
func Open(path string, log *slog.Logger) *Keeper {
	k := &Keeper{path: path, log: log, host: os.Getppid()}
	if err := device.ReadJSON(path, &k.data); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Error("учёт времени не читается, начинаю заново", "error", err)
		k.data = file{}
	}
	if k.data.Users == nil {
		k.data.Users = map[string]*user{}
	}
	return k
}

// Run опрашивает сеансы раз в секунду, пока не отменят ctx.
// after вызывается после каждого замера.
func (k *Keeper) Run(ctx context.Context, sessions func() ([]session.Session, error), after func(time.Time, []session.Session)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	lastErr := ""
	for {
		select {
		case <-ctx.Done():
			k.mu.Lock()
			k.data.Running = false
			k.save(time.Now())
			k.mu.Unlock()
			return
		case <-t.C:
		}
		list, err := sessions()
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != lastErr && msg != "" {
			k.log.Warn("не все сеансы удалось опросить", "error", err)
		}
		lastErr = msg
		now := time.Now()
		k.Tick(now, list)
		after(now, list)
	}
}

// Tick засчитывает время с прошлого замера тем, кто сейчас за компьютером.
func (k *Keeper) Tick(now time.Time, sessions []session.Session) {
	k.mu.Lock()
	defer k.mu.Unlock()
	step := now.Sub(k.lastTick)
	if k.lastTick.IsZero() || step < 0 || step > maxStep {
		step = 0
	}
	k.lastTick = now
	events := k.data.LastEvent

	for _, u := range k.data.Users {
		u.present, u.app = false, ""
	}
	for _, s := range sessions {
		u := k.data.Users[s.SID]
		if u == nil {
			u = &user{}
			k.data.Users[s.SID] = u
		}
		u.Name = s.Name
		if u.present {
			continue // второй сеанс того же пользователя время не удваивает
		}
		if s.Locked || s.Idle {
			if u.Rules != nil {
				u.roll(now)
				if !u.Usage.Status(*u.Rules, now).State.Blocked() {
					u.Idle += step
				}
			}
			continue
		}
		u.present, u.Last = true, now.UTC()
		if u.Rules != nil {
			u.roll(now)
			u.spendApp(s, now, step)
			u.Usage.Spend(*u.Rules, now, step)
		}
	}
	here := map[string]session.Session{}
	for _, s := range sessions {
		if _, ok := here[s.SID]; !ok {
			here[s.SID] = s
		}
	}
	kept := false
	if !k.started {
		k.started = true
		kept = k.restarted(now, here)
		k.data.Running, k.data.Host = true, k.host
	}
	k.powerTick(now, kept)
	k.watch(now, here)
	for _, u := range k.data.Users {
		if u.Rules == nil {
			u.state = ""
			continue
		}
		u.roll(now)
		if st := u.Usage.Status(*u.Rules, now).State; st != u.state {
			k.log.Info("состояние изменилось", "user", u.Name, "from", u.state, "to", st)
			if u.state != "" {
				k.event(now, u.Name+": "+rules.StateNames[st])
			}
			u.state = st
		}
	}
	// Номер события сохраняем сразу: повторно выданный номер сервер бы пропустил.
	if k.data.LastEvent != events || now.Sub(k.lastSave) >= saveEvery {
		k.save(now)
	}
}

func (k *Keeper) save(now time.Time) error {
	k.lastSave = now
	err := device.WriteJSON(k.path, k.data)
	if err != nil {
		k.log.Error("не удалось сохранить учёт времени", "error", err)
	}
	return err
}

// SetRules заменяет правила целиком: кого нет в списке, тот без контроля.
func (k *Keeper) SetRules(list []protocol.UserRules, now time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	next := map[string]protocol.UserRules{}
	for _, r := range list {
		if err := r.Validate(); err != nil {
			return err
		}
		for _, a := range r.Apps {
			if err := a.Validate(); err != nil {
				return err
			}
		}
		next[r.SID] = r
	}
	changed := false
	for sid, u := range k.data.Users {
		if _, ok := next[sid]; !ok && u.Rules != nil {
			u.Rules, u.AppRules, changed = nil, nil, true
			u.Usage.Locked = false // иначе вернувшийся контроль неожиданно закрыл бы экран
		}
	}
	for sid, r := range next {
		u := k.data.Users[sid]
		if u == nil {
			u = &user{}
			k.data.Users[sid] = u
		}
		if u.Rules == nil || *u.Rules != r.Settings {
			u.Rules, changed = &r.Settings, true
			u.roll(now)
		}
		if !slices.Equal(u.AppRules, r.Apps) {
			u.AppRules, changed = r.Apps, true
		}
	}
	if !changed {
		return nil
	}
	k.log.Info("правила обновлены", "users", len(next))
	return k.save(now)
}

// Extend продлевает время по команде из панели: программе app или, если она не
// указана, всему компьютеру. id защищает от повторной доставки команды.
func (k *Keeper) Extend(id int64, sid, app string, g rules.Grant, now time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if id <= k.data.LastExtend {
		return nil
	}
	u := k.data.Users[sid]
	if u == nil || u.Rules == nil {
		return errors.New("для этого пользователя контроль не включён")
	}
	if _, err := u.extend(app, g, now); err != nil {
		return err
	}
	k.data.LastExtend = id
	return k.save(now)
}

// Lock закрывает или открывает компьютер по команде из панели.
func (k *Keeper) Lock(id int64, sid string, locked bool, now time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if id <= k.data.LastExtend {
		return nil
	}
	u := k.data.Users[sid]
	if u == nil || u.Rules == nil {
		return errors.New("для этого пользователя контроль не включён")
	}
	u.roll(now)
	u.Usage.Lock(locked)
	k.data.LastExtend = id
	return k.save(now)
}

// SetLink запоминает, что не так со связью с сервером. Пусто: связь есть.
func (k *Keeper) SetLink(problem string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.link = problem
}

// UserView: пользователь под контролем, как его видит родитель.
type UserView struct {
	SID, Name string
	rules.Status
	Present bool
}

// Overview: всё, что показывает значок в учётной записи без контроля.
type Overview struct {
	Users   []UserView
	HasCode bool
	// Link: что не так со связью с сервером, пусто: всё в порядке.
	Link string
}

func (k *Keeper) Overview(now time.Time) Overview {
	k.mu.Lock()
	defer k.mu.Unlock()
	o := Overview{HasCode: k.data.CodeHash != "", Link: k.link}
	for sid, u := range k.data.Users {
		if u.Rules == nil {
			continue
		}
		u.roll(now)
		o.Users = append(o.Users, UserView{SID: sid, Name: u.Name, Status: u.Usage.Status(*u.Rules, now), Present: u.present})
		o.HasCode = o.HasCode || k.hasVoucher(sid, now)
	}
	sort.Slice(o.Users, func(i, j int) bool {
		a, b := o.Users[i], o.Users[j]
		return strings.ToLower(a.Name) < strings.ToLower(b.Name) || strings.EqualFold(a.Name, b.Name) && a.SID < b.SID
	})
	return o
}

// Welcome говорит, пора ли показать пользователю подсказку про значок в трее, и
// запоминает, что её показали.
func (k *Keeper) Welcome(sid, name string, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	u := k.data.Users[sid]
	if u == nil {
		u = &user{Name: name}
		k.data.Users[sid] = u
	}
	if u.Welcomed {
		return false
	}
	u.Welcomed = true
	k.save(now)
	return true
}

// PinTray говорит, пора ли вывести значок пользователя под контролем на панель
// задач: Windows прячет новые значки за стрелкой, и остатка времени не видно.
// Делается один раз: если потом значок спрячут обратно, это решение хозяина.
func (k *Keeper) PinTray(sid string, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	u := k.data.Users[sid]
	if u == nil || u.Rules == nil || u.Pinned {
		return false
	}
	u.Pinned = true
	k.save(now)
	return true
}

// Report описывает всех замеченных пользователей для сервера.
func (k *Keeper) Report(now time.Time) []protocol.UserReport {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := []protocol.UserReport{}
	for sid, u := range k.data.Users {
		r := protocol.UserReport{SID: sid, Name: u.Name, Present: u.present}
		if u.Rules != nil {
			u.roll(now)
			r.Apps = u.appReports(now)
			st := u.Usage.Status(*u.Rules, now)
			r.State, r.Locked = st.State, u.Usage.Locked
			r.ActiveSeconds = int64(u.Usage.Active / time.Second)
			r.ExtraSeconds = int64(u.Usage.Extra / time.Second)
			r.RemainingSeconds = -1
			if st.Remaining != rules.Unlimited {
				r.RemainingSeconds = int64(st.Remaining / time.Second)
			}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SID < out[j].SID })
	return out
}
