package timekeeper

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

const (
	maxFails  = 5
	lockout   = 5 * time.Minute
	maxEvents = 200
)

// View: то, что нужно показать пользователю на экране.
type View struct {
	State     rules.State
	Remaining time.Duration
	// Opens: когда заблокированный компьютер откроется сам. Нулевое: неизвестно.
	Opens   time.Time
	HasCode bool
	// Apps: все ограниченные программы.
	Apps []AppView
	// Used: сколько потрачено за сегодня. Limit: дневной лимит, 0: его нет.
	Used, Limit time.Duration
}

// View возвращает false, если пользователь не под контролем.
func (k *Keeper) View(sid string, now time.Time) (View, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	u := k.data.Users[sid]
	if u == nil || u.Rules == nil {
		return View{}, false
	}
	u.roll(now)
	st := u.Usage.Status(*u.Rules, now)
	v := View{State: st.State, Remaining: st.Remaining, HasCode: k.data.CodeHash != "" || k.hasVoucher(sid, now), Apps: u.appViews(now),
		Used: u.Usage.Active + u.Usage.Extra, Limit: time.Duration(u.Rules.LimitMinutes) * time.Minute}
	if st.State.Blocked() {
		v.Opens = u.Usage.Opens(*u.Rules, now)
	}
	return v, true
}

// SetCode принимает хеш родительского кода с сервера.
func (k *Keeper) SetCode(hash string, now time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if hash == k.data.CodeHash {
		return nil
	}
	k.data.CodeHash = hash
	k.data.CodeFails, k.data.CodeUntil = 0, time.Time{}
	return k.save(now)
}

// SetVouchers принимает с сервера действующие одноразовые коды. Уже введённые
// помним, пока сервер о них не узнает: иначе код сработал бы второй раз.
func (k *Keeper) SetVouchers(list []protocol.Voucher, now time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	live := map[int64]bool{}
	next := []protocol.Voucher{}
	for _, v := range list {
		live[v.ID] = true
		if !slices.ContainsFunc(k.data.Used, func(u protocol.UsedVoucher) bool { return u.ID == v.ID }) {
			next = append(next, v)
		}
	}
	used := slices.DeleteFunc(slices.Clone(k.data.Used), func(u protocol.UsedVoucher) bool { return !live[u.ID] })
	if slices.Equal(next, k.data.Vouchers) && len(used) == len(k.data.Used) {
		return nil
	}
	k.data.Vouchers, k.data.Used = next, used
	return k.save(now)
}

// UsedVouchers: введённые одноразовые коды, о которых надо сообщить серверу.
func (k *Keeper) UsedVouchers() []protocol.UsedVoucher {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.data.Used)
}

func (k *Keeper) hasVoucher(sid string, now time.Time) bool {
	return slices.ContainsFunc(k.data.Vouchers, func(v protocol.Voucher) bool { return v.SID == sid && v.Expires > now.Unix() })
}

// UnlockWithCode продлевает время программы app или, если она не указана, всего
// компьютера. Подходит родительский код и одноразовый код из панели: у того
// время и программа свои, а g не учитывается. Возвращает, что именно продлено.
// Попытки идут строго по одной, а их счётчик хранится на диске и переживает
// перезагрузку.
func (k *Keeper) UnlockWithCode(sid, code, app string, g rules.Grant, now time.Time) (string, error) {
	k.codeMu.Lock()
	defer k.codeMu.Unlock()

	k.mu.Lock()
	hash, until := k.data.CodeHash, k.data.CodeUntil
	var vouchers []protocol.Voucher
	for _, v := range k.data.Vouchers {
		if v.SID == sid {
			vouchers = append(vouchers, v)
		}
	}
	k.mu.Unlock()
	if hash == "" && len(vouchers) == 0 {
		return "", errors.New("Код ещё не задан. Время можно продлить в веб-панели.")
	}
	if wait := until.Sub(now); wait > 0 {
		return "", fmt.Errorf("Слишком много попыток. Подождите %d мин.", int((min(wait, lockout)+time.Minute-1)/time.Minute))
	}
	var voucher *protocol.Voucher
	digits := strings.ReplaceAll(strings.TrimSpace(code), " ", "") // в панели код показан с пробелом
	for i, v := range vouchers {
		if protocol.VoucherHash(v.Salt, digits) == v.Hash {
			voucher = &vouchers[i]
			break
		}
	}
	// Проверка нарочно медленная, поэтому учёт времени она не держит.
	ok := voucher != nil || hash != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(code)) == nil

	k.mu.Lock()
	defer k.mu.Unlock()
	u := k.data.Users[sid]
	if u == nil || u.Rules == nil {
		return "", errors.New("Ограничения для этого пользователя уже сняты.")
	}
	if !ok {
		k.data.CodeFails++
		left := maxFails - k.data.CodeFails
		k.event(now, u.Name+": неверный код на компьютере")
		if left <= 0 {
			k.data.CodeFails, k.data.CodeUntil = 0, now.Add(lockout).UTC()
			k.event(now, "Ввод кода закрыт на 5 минут")
		}
		if err := k.save(now); err != nil {
			return "", errors.New("Не удалось сохранить данные, попробуйте позже.")
		}
		if left <= 0 {
			return "", errors.New("Неверный код. Следующая попытка через 5 минут.")
		}
		return "", fmt.Errorf("Неверный код. Осталось попыток: %d.", left)
	}
	// Верный код обнуляет счётчик, даже если само продление не подошло.
	k.data.CodeFails = 0
	how := "по коду на компьютере"
	if voucher != nil {
		if voucher.Expires <= now.Unix() {
			return "", errors.New("Срок этого кода истёк. Попросите новый.")
		}
		app, g, how = voucher.App, rules.Grant{Minutes: voucher.Minutes}, "по одноразовому коду"
	}
	name, err := u.extend(app, g, now)
	if err != nil {
		return "", err
	}
	if voucher != nil {
		id := voucher.ID
		k.data.Vouchers = slices.DeleteFunc(k.data.Vouchers, func(v protocol.Voucher) bool { return v.ID == id })
		k.data.Used = append(k.data.Used, protocol.UsedVoucher{ID: id, Time: now.Unix()})
	}
	what := "Компьютер"
	if name != "" {
		what = name
		name += ", "
	}
	k.event(now, fmt.Sprintf("%s: %s%s %s", u.Name, name, g, how))
	k.save(now)
	return what + ": " + g.String(), nil
}

func (k *Keeper) event(at time.Time, text string) {
	k.data.LastEvent++
	k.data.Events = append(k.data.Events, protocol.AgentEvent{ID: k.data.LastEvent, Time: at.Unix(), Text: text})
	if n := len(k.data.Events); n > maxEvents {
		k.data.Events = slices.Delete(k.data.Events, 0, n-maxEvents)
	}
}

// Event добавляет запись для журнала в панели. Без связи записи копятся на диске.
func (k *Keeper) Event(now time.Time, text string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.event(now, text)
	k.save(now)
}

func (k *Keeper) Events() []protocol.AgentEvent {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.data.Events)
}

// Delivered забывает события и завершённые дни, которые сервер уже получил.
func (k *Keeper) Delivered(sent []protocol.AgentEvent, days []protocol.DayReport, power []protocol.PowerDay, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	changed := len(sent) > 0
	if changed {
		last := sent[len(sent)-1].ID
		k.data.Events = slices.DeleteFunc(k.data.Events, func(e protocol.AgentEvent) bool { return e.ID <= last })
	}
	for _, d := range days {
		if u := k.data.Users[d.SID]; d.Final && u != nil {
			u.Past = slices.DeleteFunc(u.Past, func(p protocol.DayReport) bool { return p.Day == d.Day })
			changed = true
		}
	}
	for _, d := range power {
		if d.Final {
			k.data.Power.Past = slices.DeleteFunc(k.data.Power.Past, func(p protocol.PowerDay) bool { return p.Day == d.Day })
			changed = true
		}
	}
	if changed {
		k.save(now)
	}
}
