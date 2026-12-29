//go:build windows

// zontik-launcher: служба Windows, которая держит агент запущенным и безопасно
// переключает его версии.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows/svc"

	"github.com/goosecrew/zontik/internal/client"
	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/supervisor"
)

const usage = `Использование (install и uninstall нужны права администратора):
  zontik-launcher install -server https://адрес -code XXXX-XXXX
  zontik-launcher uninstall

Для разработки, без установки службы:
  zontik-launcher enroll -data папка -server http://localhost:8080 -code XXXX-XXXX
  zontik-launcher run -data папка [-dev]`

func main() {
	if isService, err := svc.IsWindowsService(); err == nil && isService {
		runService()
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("не указана команда\n\n" + usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ExitOnError)
	data := fs.String("data", "", "папка с данными")
	server := fs.String("server", "", "адрес сервера")
	code := fs.String("code", "", "код подключения из веб-панели")
	insecure := fs.Bool("insecure", false, "разрешить http:// в домашней сети")
	dev := fs.Bool("dev", false, "не показывать ничего на экране, только писать в лог")
	health := fs.Duration("health-timeout", 2*time.Minute, "сколько ждать связи от новой версии")
	stable := fs.Duration("stable", 15*time.Second, "сколько новая версия должна проработать")
	fs.Parse(args[1:])

	switch args[0] {
	case "install":
		if err := checkServer(*server, *insecure); err != nil {
			return err
		}
		return install(*server, *code)
	case "uninstall":
		return uninstall()
	case "enroll":
		if *data == "" {
			return errors.New("укажите -data")
		}
		if err := checkServer(*server, *insecure); err != nil {
			return err
		}
		if err := os.MkdirAll(*data, 0o700); err != nil {
			return err
		}
		return enroll(device.Dir(*data), *server, *code)
	case "run":
		if *data == "" {
			return errors.New("укажите -data")
		}
		key, err := signing.EmbeddedKey()
		if err != nil {
			return err
		}
		s := supervisor.New(device.Dir(*data), key, slog.New(slog.NewTextHandler(os.Stderr, nil)), os.Stderr)
		s.HealthTimeout, s.Stable = *health, *stable
		if *dev {
			s.AgentArgs = []string{"-dev"}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return s.Run(ctx)
	}
	return fmt.Errorf("неизвестная команда %q\n\n%s", args[0], usage)
}

func checkServer(server string, insecure bool) error {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("укажите адрес сервера, например -server https://zontik.example.com")
	}
	local := u.Hostname() == "localhost" || strings.HasPrefix(u.Hostname(), "127.")
	if u.Scheme == "http" && !local && !insecure {
		return errors.New("по http:// токен устройства передаётся открыто; если это домашняя сеть, добавьте -insecure")
	}
	return nil
}

// enroll подключает устройство и ставит первую версию агента с сервера.
func enroll(dir device.Dir, server, code string) error {
	key, err := signing.EmbeddedKey()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	hostname, _ := os.Hostname()
	resp, err := client.Client{Server: server}.Enroll(ctx, protocol.EnrollRequest{Code: code, Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH})
	if err != nil {
		return err
	}
	api := client.Client{Server: server, Token: resp.Token}
	v, err := dir.Install(key, resp.Release, func(v string) (io.ReadCloser, error) { return api.Download(ctx, v) })
	if err != nil {
		return err
	}
	if err := dir.SaveConfig(device.Config{Server: server, DeviceID: resp.DeviceID, Token: resp.Token}); err != nil {
		return err
	}
	if err := dir.SaveState(device.State{Current: v}); err != nil {
		return err
	}
	fmt.Println("Компьютер подключён, версия агента", v)
	return nil
}

// rotatingLog хранит текущий лог и один предыдущий.
type rotatingLog struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

const maxLog = 5 << 20

func (l *rotatingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size+int64(len(p)) > maxLog {
		l.f.Close()
		l.f = nil
		os.Rename(l.path, l.path+".old")
	}
	if l.f == nil {
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return 0, err
		}
		l.f, l.size = f, 0
		if st, err := f.Stat(); err == nil {
			l.size = st.Size()
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}
