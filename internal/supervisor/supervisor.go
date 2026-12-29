// Package supervisor запускает агент, следит за ним и переключает версии.
//
// Агент общается с launcher через stdout, по одному событию в строке:
//
//	healthy            агент связался с сервером и обработал ответ
//	staged <версия>    новая версия скачана, можно переключаться
//
// Закрытый stdin означает для агента «завершайся».
package supervisor

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/version"
)

type Supervisor struct {
	Dir       device.Dir
	Key       ed25519.PublicKey
	Log       *slog.Logger
	AgentLog  io.Writer
	AgentArgs []string

	// HealthTimeout: сколько новая версия может не выходить на связь.
	HealthTimeout time.Duration
	// Stable: сколько она должна проработать после этого, чтобы её оставили.
	Stable time.Duration
	// StopTimeout: сколько ждать добровольного завершения.
	StopTimeout time.Duration
	// Backoff и MaxBackoff: паузы между перезапусками упавшего агента.
	Backoff, MaxBackoff time.Duration
}

func New(dir device.Dir, key ed25519.PublicKey, log *slog.Logger, agentLog io.Writer) *Supervisor {
	return &Supervisor{
		Dir: dir, Key: key, Log: log, AgentLog: agentLog,
		HealthTimeout: 2 * time.Minute, Stable: 15 * time.Second, StopTimeout: 10 * time.Second,
		Backoff: time.Second, MaxBackoff: time.Minute,
	}
}

// Run работает до отмены ctx.
func (s *Supervisor) Run(ctx context.Context) error {
	backoff := s.Backoff
	for ctx.Err() == nil {
		st, err := s.Dir.LoadState()
		if err != nil {
			return fmt.Errorf("состояние не читается: %w", err)
		}
		v, trial, err := s.choose(&st)
		if err != nil {
			return err
		}
		started := time.Now()
		switched, err := s.runOnce(ctx, &st, v, trial)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			s.Log.Warn("агент остановился", "version", v, "error", err)
		}
		if trial || switched {
			backoff = s.Backoff
			continue
		}
		if time.Since(started) > s.MaxBackoff {
			backoff = s.Backoff
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, s.MaxBackoff)
	}
	return nil
}

// choose решает, что запускать. Попытка записывается до запуска: если новая
// версия уронит весь компьютер, она всё равно не будет пробоваться вечно.
func (s *Supervisor) choose(st *device.State) (v string, trial bool, err error) {
	if t := st.Trial; t != "" {
		verr := s.Dir.Verify(s.Key, t)
		if verr == nil && st.Attempts[t] < device.MaxAttempts {
			if st.Attempts == nil {
				st.Attempts = map[string]int{}
			}
			st.Attempts[t]++
			return t, true, s.Dir.SaveState(*st)
		}
		s.Log.Warn("новая версия отклонена", "version", t, "error", verr)
		st.Trial = ""
		if err := s.Dir.SaveState(*st); err != nil {
			return "", false, err
		}
	}
	for _, v := range []string{st.Current, st.Previous} {
		if v == "" {
			continue
		}
		if err = s.Dir.Verify(s.Key, v); err == nil {
			return v, false, nil
		}
		s.Log.Error("версия повреждена", "version", v, "error", err)
	}
	return "", false, fmt.Errorf("нет ни одной исправной версии агента: %w", err)
}

// runOnce запускает версию и ждёт её завершения. switched сообщает, что агент
// остановлен ради новой версии.
func (s *Supervisor) runOnce(ctx context.Context, st *device.State, v string, trial bool) (switched bool, err error) {
	s.Log.Info("запускаю агент", "version", v, "trial", trial)
	cmd := exec.Command(s.Dir.AgentPath(v), append([]string{"-data", string(s.Dir)}, s.AgentArgs...)...)
	cmd.Dir = string(s.Dir)
	cmd.Stderr = s.AgentLog
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return false, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err := cmd.Start(); err != nil {
		return false, s.finishTrial(st, v, trial, err)
	}

	events := make(chan string)
	exited := make(chan error, 1)
	go func() {
		for sc := bufio.NewScanner(stdout); sc.Scan(); {
			events <- strings.TrimSpace(sc.Text())
		}
		close(events)
		exited <- cmd.Wait()
	}()
	stop := func() {
		stdin.Close()
		kill := time.AfterFunc(s.StopTimeout, func() { cmd.Process.Kill() })
		defer kill.Stop()
		for range events {
		}
		<-exited
	}

	var deadline <-chan time.Time
	if trial {
		deadline = time.After(s.HealthTimeout)
	}
	healthy := false
	for {
		select {
		case <-ctx.Done():
			stop()
			if trial {
				// Выключение компьютера не вина новой версии.
				st.Attempts[v]--
				return false, s.Dir.SaveState(*st)
			}
			return false, nil

		case <-deadline:
			if !healthy {
				cmd.Process.Kill()
				stop()
				return false, s.finishTrial(st, v, trial, fmt.Errorf("не вышел на связь за %s", s.HealthTimeout))
			}
			deadline, trial = nil, false
			st.Previous, st.Current, st.Trial = st.Current, v, ""
			delete(st.Attempts, v)
			if err := s.Dir.SaveState(*st); err != nil {
				s.Log.Error("не удалось сохранить состояние", "error", err)
				continue
			}
			s.Log.Info("новая версия принята", "version", v, "previous", st.Previous)
			if err := s.Dir.Prune(st.Current, st.Previous); err != nil {
				s.Log.Warn("не удалось удалить старые версии", "error", err)
			}

		case e, ok := <-events:
			if !ok {
				err := <-exited
				if err == nil {
					err = fmt.Errorf("завершился сам")
				}
				return false, s.finishTrial(st, v, trial, err)
			}
			if e == "healthy" {
				if trial && !healthy {
					deadline = time.After(s.Stable)
				}
				healthy = true
				continue
			}
			next, ok := strings.CutPrefix(e, "staged ")
			if !ok || trial || !s.acceptable(*st, next, v) {
				continue
			}
			st.Trial = next
			if err := s.Dir.SaveState(*st); err != nil {
				s.Log.Error("не удалось сохранить состояние", "error", err)
				st.Trial = ""
				continue
			}
			s.Log.Info("переключаюсь на новую версию", "from", v, "to", next)
			stop()
			return true, nil
		}
	}
}

func (s *Supervisor) acceptable(st device.State, next, current string) bool {
	if !version.Newer(next, current) || st.Attempts[next] >= device.MaxAttempts {
		s.Log.Warn("обновление отклонено", "version", next)
		return false
	}
	if err := s.Dir.Verify(s.Key, next); err != nil {
		s.Log.Warn("обновление не прошло проверку", "version", next, "error", err)
		return false
	}
	return true
}

// finishTrial возвращает прежнюю версию, если новая не справилась.
func (s *Supervisor) finishTrial(st *device.State, v string, trial bool, cause error) error {
	if !trial {
		return cause
	}
	s.Log.Warn("откат обновления", "version", v, "back_to", st.Current, "attempt", st.Attempts[v], "error", cause)
	st.Trial = ""
	if err := s.Dir.SaveState(*st); err != nil {
		return err
	}
	return cause
}
