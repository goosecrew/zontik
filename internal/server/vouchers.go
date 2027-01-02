package server

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
)

const (
	// maxVouchers: столько действующих кодов может быть у одного пользователя.
	maxVouchers = 10
	// voucherShown: сколько использованный или истёкший код ещё виден в панели.
	// Столько же истёкший код присылается агенту, чтобы тот ответил «срок истёк».
	voucherShown = 24 * time.Hour
)

var errTooManyVouchers = errors.New("слишком много действующих кодов, отмените лишние")

// Voucher: одноразовый код. Ребёнок вводит его сам и получает ровно столько
// времени, сколько назначил родитель.
type Voucher struct {
	ID                                        int64
	SID, Code                                 string
	Minutes                                   int
	App, AppName                              string
	CreatedAt, ExpiresAt, DeliveredAt, UsedAt int64
}

// Pin: код, как его удобно диктовать: «123 456».
func (v Voucher) Pin() string {
	if len(v.Code) != 6 {
		return v.Code
	}
	return v.Code[:3] + " " + v.Code[3:]
}

// What: что и на сколько продлевает код.
func (v Voucher) What() string {
	what := "компьютер"
	if v.App != "" {
		what = v.AppName
	}
	return fmt.Sprintf("+%d мин, %s", v.Minutes, what)
}

// --- хранение

func (s *Store) NewVoucher(deviceID, sid string, minutes int, app, appName string, ttl time.Duration) (string, error) {
	now := s.now()
	var live int
	err := s.db.QueryRow(`SELECT count(*) FROM vouchers WHERE device_id = ? AND sid = ? AND used_at = 0 AND cancelled_at = 0 AND expires_at > ?`,
		deviceID, sid, now.Unix()).Scan(&live)
	if err != nil {
		return "", err
	}
	if live >= maxVouchers {
		return "", errTooManyVouchers
	}
	parent, _ := s.Secret("child_code")
	for range 50 {
		n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
		if err != nil {
			return "", err
		}
		code := fmt.Sprintf("%06d", n)
		// Код не должен совпасть с другим действующим кодом и с родительским.
		var same int
		err = s.db.QueryRow(`SELECT count(*) FROM vouchers WHERE device_id = ? AND code = ? AND used_at = 0 AND cancelled_at = 0 AND expires_at > ?`,
			deviceID, code, now.Add(-voucherShown).Unix()).Scan(&same)
		if err != nil {
			return "", err
		}
		if same > 0 || code == parent {
			continue
		}
		salt := randomToken()[:16]
		_, err = s.db.Exec(`INSERT INTO vouchers (device_id, sid, code, salt, hash, minutes, app, app_name, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			deviceID, sid, code, salt, protocol.VoucherHash(salt, code), minutes, app, appName, now.Unix(), now.Add(ttl).Unix())
		return code, err
	}
	return "", errors.New("не удалось подобрать код, попробуйте ещё раз")
}

// Vouchers возвращает коды для страницы компьютера, по SID: действующие и те, что
// недавно использованы или истекли. Новые сверху.
func (s *Store) Vouchers(deviceID string) (map[string][]Voucher, error) {
	edge := s.now().Add(-voucherShown).Unix()
	rows, err := s.db.Query(`SELECT id, sid, code, minutes, app, app_name, created_at, expires_at, delivered_at, used_at FROM vouchers
		WHERE device_id = ? AND cancelled_at = 0 AND expires_at > ? AND (used_at = 0 OR used_at > ?) ORDER BY id DESC`, deviceID, edge, edge)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Voucher{}
	for rows.Next() {
		var v Voucher
		if err := rows.Scan(&v.ID, &v.SID, &v.Code, &v.Minutes, &v.App, &v.AppName, &v.CreatedAt, &v.ExpiresAt, &v.DeliveredAt, &v.UsedAt); err != nil {
			return nil, err
		}
		out[v.SID] = append(out[v.SID], v)
	}
	return out, rows.Err()
}

// AgentVouchers отдаёт агенту коды, которыми ещё можно воспользоваться, и
// отмечает, что компьютер о них узнал. Список никогда не nil.
func (s *Store) AgentVouchers(deviceID string) ([]protocol.Voucher, error) {
	now := s.now()
	rows, err := s.db.Query(`SELECT id, sid, salt, hash, minutes, app, expires_at FROM vouchers
		WHERE device_id = ? AND used_at = 0 AND cancelled_at = 0 AND expires_at > ? ORDER BY id`, deviceID, now.Add(-voucherShown).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.Voucher{}
	for rows.Next() {
		var v protocol.Voucher
		if err := rows.Scan(&v.ID, &v.SID, &v.Salt, &v.Hash, &v.Minutes, &v.App, &v.Expires); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // соединение с базой одно
	if len(out) > 0 {
		_, err = s.db.Exec(`UPDATE vouchers SET delivered_at = ? WHERE device_id = ? AND delivered_at = 0 AND used_at = 0 AND cancelled_at = 0`, now.Unix(), deviceID)
	}
	return out, err
}

// UseVouchers отмечает коды, которые ввели на компьютере. Сам код после этого не
// хранится.
func (s *Store) UseVouchers(deviceID string, used []protocol.UsedVoucher) error {
	now := s.now().Unix()
	for _, u := range used {
		if _, err := s.db.Exec(`UPDATE vouchers SET used_at = ?, code = '' WHERE id = ? AND device_id = ? AND used_at = 0`, max(min(u.Time, now), 1), u.ID, deviceID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CancelVoucher(deviceID, sid string, id int64) error {
	_, err := s.db.Exec(`UPDATE vouchers SET cancelled_at = ?, code = '' WHERE id = ? AND device_id = ? AND sid = ? AND used_at = 0`, s.now().Unix(), id, deviceID, sid)
	return err
}

// --- страница

func (s *Server) fillVouchers(deviceID string, users []User) error {
	all, err := s.store.Vouchers(deviceID)
	if err != nil {
		return err
	}
	for i := range users {
		users[i].Codes = all[users[i].SID]
	}
	return nil
}

// voucherLive: кодом ещё можно воспользоваться.
func (s *Server) voucherLive(v Voucher) bool {
	return v.UsedAt == 0 && v.ExpiresAt > s.store.now().Unix()
}

// voucherText: что сейчас с кодом.
func (s *Server) voucherText(v Voucher) string {
	switch {
	case v.UsedAt != 0:
		return "использован в " + s.clock(v.UsedAt)
	case !s.voucherLive(v):
		return "срок истёк"
	case v.DeliveredAt == 0:
		return "до " + s.clock(v.ExpiresAt) + ", заработает, когда компьютер выйдет на связь"
	}
	return "действует до " + s.clock(v.ExpiresAt)
}

// clock пишет время коротко: «18:40», а если это не сегодня, то с датой.
func (s *Server) clock(unix int64) string {
	t := time.Unix(unix, 0)
	if t.Format(time.DateOnly) == s.store.now().Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("02.01 15:04")
}

// --- действия родителя

var voucherLife = map[string]time.Duration{"15": 15 * time.Minute, "60": time.Hour, "1440": 24 * time.Hour}

func (s *Server) newVoucher(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findManaged(w, r)
	if !ok {
		return
	}
	minutes, err := strconv.Atoi(r.FormValue("minutes"))
	if err != nil || minutes < 1 || minutes > rules.MaxExtension {
		http.Error(w, "укажите время от 1 до 720 минут", http.StatusBadRequest)
		return
	}
	ttl, ok := voucherLife[r.FormValue("ttl")]
	if !ok {
		ttl = time.Hour
	}
	var app rules.App
	if r.FormValue("path") != "" {
		if app, ok = s.findApp(w, r, d, u); !ok {
			return
		}
	}
	if _, err := s.store.NewVoucher(d.ID, u.SID, minutes, app.Path, app.Name, ttl); errors.Is(err, errTooManyVouchers) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	what := ""
	if app.Path != "" {
		what = ", " + app.Name
	}
	s.event("веб", d.Name, fmt.Sprintf("%s: создан одноразовый код на %d мин%s", u.Name, minutes, what))
	http.Redirect(w, r, "/devices/"+d.ID+"#v-"+u.SID, http.StatusSeeOther)
}

func (s *Server) cancelVoucher(w http.ResponseWriter, r *http.Request) {
	d, u, ok := s.findUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "не указан код", http.StatusBadRequest)
		return
	}
	if err := s.store.CancelVoucher(d.ID, u.SID, id); err != nil {
		s.fail(w, err)
		return
	}
	s.event("веб", d.Name, u.Name+": одноразовый код отменён")
	http.Redirect(w, r, "/devices/"+d.ID+"#v-"+u.SID, http.StatusSeeOther)
}
