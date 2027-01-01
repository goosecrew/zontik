//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/supervisor"
)

const serviceName = "Zontik"

// installDir лежит в Program Files: обычный пользователь не может ни подменить
// там файлы, ни заранее создать папку со своими правами.
func installDir() (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return filepath.Join(base, "Zontik"), err
}

type service struct{}

func runService() {
	if err := svc.Run(serviceName, service{}); err != nil {
		os.Exit(1)
	}
}

func (service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	exe, err := os.Executable()
	if err != nil {
		return true, 1
	}
	dir := device.Dir(filepath.Join(filepath.Dir(exe), "data"))
	out := &rotatingLog{path: dir.LogPath()}
	log := slog.New(slog.NewTextHandler(out, nil))
	key, err := signing.EmbeddedKey()
	if err != nil {
		log.Error(err.Error())
		return true, 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- supervisor.New(dir, key, log, out).Run(ctx) }()

	const accepted = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.Running, Accepts: accepted}
	for {
		select {
		case err := <-done:
			// Ненулевой код: Windows перезапустит службу по правилам восстановления.
			log.Error("служба остановилась", "error", err)
			return true, 3
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 15000}
				cancel()
				<-done
				return false, 0
			}
		}
	}
}

func connect() (*mgr.Mgr, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil, errors.New("запустите команду от имени администратора")
	}
	return mgr.Connect()
}

func install(server, code string) (err error) {
	m, err := connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(serviceName); err == nil {
		defer s.Close()
		if st, err := s.Query(); err == nil && st.State == svc.Stopped {
			return errors.New("служба Zontik есть, но остановлена: похоже, прошлая установка оборвалась; выполните uninstall и установите заново с новым кодом")
		}
		return errors.New("Zontik уже установлен; чтобы переустановить, сначала выполните uninstall")
	}
	root, err := installDir()
	if err != nil {
		return err
	}
	if _, err := os.Stat(root); err == nil {
		return fmt.Errorf("от прошлой установки осталась папка %s; выполните uninstall и повторите", root)
	}
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(root) // папку создали мы сами, см. проверку выше
		}
	}()
	// Токен и журнал читают только SYSTEM и администраторы.
	if err := restrict(data); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	exe := filepath.Join(root, "zontik-launcher.exe")
	if err := copyFile(self, exe); err != nil {
		return err
	}
	if err := enroll(device.Dir(data), server, code); err != nil {
		return err
	}
	// Шаги печатаются до выполнения: если антивирус оборвёт установщик, ошибки
	// не будет, и только последняя строка покажет, где он остановился.
	fmt.Println("Создаю службу...")
	s, err := m.CreateService(serviceName, exe, mgr.Config{
		DisplayName: "Zontik: родительский контроль",
		Description: "Следит за временем за компьютером по правилам, которые задали родители.",
		StartType:   mgr.StartAutomatic,
	})
	if err != nil {
		return err
	}
	defer s.Close()
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	err = errors.Join(
		s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 86400),
		s.SetRecoveryActionsOnNonCrashFailures(true),
	)
	if err == nil {
		fmt.Println("Запускаю службу...")
		err = s.Start()
	}
	if err != nil {
		s.Delete()
		return err
	}
	fmt.Println("Готово: служба Zontik запущена.")
	return nil
}

// uninstall убирает и остатки: службу без папки и папку без службы.
func uninstall() error {
	m, err := connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	root, err := installDir()
	if err != nil {
		return err
	}
	s, err := m.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			fmt.Println("Zontik на этом компьютере не установлен, удалять нечего.")
			return nil
		}
		return removeFiles(root)
	}
	if err != nil {
		return err
	}
	defer s.Close()
	if st, err := s.Control(svc.Stop); err == nil {
		for i := 0; st.State != svc.Stopped && i < 40; i++ {
			time.Sleep(500 * time.Millisecond)
			if st, err = s.Query(); err != nil {
				return err
			}
		}
	}
	if err := s.Delete(); err != nil {
		return err
	}
	return removeFiles(root)
}

func removeFiles(root string) (err error) {
	// Окна и антивирус отпускают файлы не сразу после остановки службы.
	for i := 0; i < 20; i++ {
		if err = os.RemoveAll(root); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("служба удалена, а папка %s занята; перезагрузите компьютер и повторите uninstall: %w", root, err)
	}
	fmt.Println("Zontik удалён.")
	return nil
}

func restrict(path string) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
