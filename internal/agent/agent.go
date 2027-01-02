// Package agent содержит основной цикл агента: связь с сервером, выполнение
// команд и скачивание обновлений.
package agent

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"slices"
	"time"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/timekeeper"
	"github.com/goosecrew/zontik/internal/version"
)

type Agent struct {
	Dir     device.Dir
	Key     ed25519.PublicKey
	Version string
	Log     *slog.Logger
	// Events: канал связи с launcher, см. пакет supervisor.
	Events io.Writer
	// Message показывает сообщение на экране.
	Message func(text string) error
	// Time считает время. Правила действуют и без связи с сервером.
	Time *timekeeper.Keeper

	client  client.Client
	blocked []string
}

func (a *Agent) Run(ctx context.Context) error {
	cfg, err := a.Dir.LoadConfig()
	if err != nil {
		return err
	}
	st, err := a.Dir.LoadState()
	if err != nil {
		return err
	}
	a.client = client.Client{Server: cfg.Server, Token: cfg.Token}
	a.blocked = st.Blocked()
	a.Log.Info("агент запущен", "version", a.Version)

	hostname, _ := os.Hostname()
	var results []protocol.CommandResult
	poll, healthy, lastErr, staged := 10*time.Second, false, "", ""
	for {
		events, days, power := a.Time.Events(), a.Time.Days(time.Now()), a.Time.Power()
		resp, err := a.client.Sync(ctx, protocol.SyncRequest{
			Version: a.Version, Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Blocked: a.blocked, Results: results, Users: a.Time.Report(time.Now()), Events: events, Days: days,
			Power: &power, Used: a.Time.UsedVouchers(),
		})
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			// Одну и ту же ошибку не повторяем каждые 10 секунд.
			if err.Error() != lastErr {
				a.Log.Warn("нет связи с сервером", "error", err)
			}
			lastErr = err.Error()
			a.Time.SetLink(linkProblem(err))
		} else {
			if lastErr != "" {
				a.Log.Info("связь восстановлена")
				lastErr = ""
			}
			a.Time.SetLink("")
			a.Time.Delivered(events, days, power.Days, time.Now())
			if resp.Rules != nil {
				err := errors.Join(a.Time.SetRules(resp.Rules, time.Now()), a.Time.SetCode(resp.CodeHash, time.Now()))
				if err != nil {
					a.Log.Error("не удалось сохранить правила", "error", err)
				}
			}
			if resp.Vouchers != nil {
				if err := a.Time.SetVouchers(resp.Vouchers, time.Now()); err != nil {
					a.Log.Error("не удалось сохранить одноразовые коды", "error", err)
				}
			}
			results = a.execute(resp.Commands)
			if !healthy {
				healthy = true
				fmt.Fprintln(a.Events, "healthy")
			}
			poll = time.Duration(min(max(resp.PollSeconds, 1), 300)) * time.Second
			if resp.Update != nil {
				if v := a.stage(ctx, *resp.Update); v != "" && v != staged {
					staged = v
					fmt.Fprintln(a.Events, "staged", v)
				}
			}
			if len(results) > 0 {
				continue // сразу сообщаем результат
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// linkProblem объясняет родителю, почему нет связи с панелью.
func linkProblem(err error) string {
	var status *client.StatusError
	if errors.As(err, &status) && status.Code == 401 {
		return "компьютер удалён из панели, подключите его заново"
	}
	return "нет связи с сервером"
}

func (a *Agent) execute(commands []protocol.Command) []protocol.CommandResult {
	var out []protocol.CommandResult
	for _, c := range commands {
		var err error
		switch c.Type {
		case protocol.CommandMessage:
			err = a.Message(c.Text)
		case protocol.CommandExtend:
			err = a.Time.Extend(c.ID, c.SID, "", rules.Grant{Minutes: c.Minutes}, time.Now())
		case protocol.CommandExtendApp:
			if c.App == "" || c.Grant == nil {
				err = errors.New("не указано, какой программе и сколько добавить")
			} else {
				err = a.Time.Extend(c.ID, c.SID, c.App, *c.Grant, time.Now())
			}
		case protocol.CommandLock, protocol.CommandUnlock:
			err = a.Time.Lock(c.ID, c.SID, c.Type == protocol.CommandLock, time.Now())
		default:
			err = fmt.Errorf("агент %s не знает команду %q", a.Version, c.Type)
		}
		r := protocol.CommandResult{ID: c.ID}
		if err != nil {
			r.Error = err.Error()
		}
		a.Log.Info("команда выполнена", "id", c.ID, "type", c.Type, "error", r.Error)
		out = append(out, r)
	}
	return out
}

// stage скачивает обновление и возвращает его версию, если оно годится.
func (a *Agent) stage(ctx context.Context, s signing.Signed) string {
	m, err := signing.Open(a.Key, s)
	if err != nil {
		a.Log.Warn("обновление отклонено", "error", err)
		return ""
	}
	if !version.Newer(m.Version, a.Version) || slices.Contains(a.blocked, m.Version) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	v, err := a.Dir.Install(a.Key, s, func(v string) (io.ReadCloser, error) { return a.client.Download(ctx, v) })
	if err != nil {
		a.Log.Warn("не удалось скачать обновление", "version", m.Version, "error", err)
		return ""
	}
	return v
}
