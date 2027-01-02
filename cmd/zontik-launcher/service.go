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
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/rotlog"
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
	out := &rotlog.File{Path: dir.LogPath()}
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

// install ставит Zontik. Команду можно повторять: если он уже стоит, она подключит
// его к панели заново, а остатки оборванной или удалённой руками установки уберёт
// сама.
func install(server, code string) (err error) {
	m, err := connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	root, err := installDir()
	if err != nil {
		return err
	}
	exe, data := filepath.Join(root, "zontik-launcher.exe"), filepath.Join(root, "data")
	if s, err := m.OpenService(serviceName); err == nil {
		if exists(exe) && exists(data) {
			defer s.Close()
			return reconnect(s, exe, device.Dir(data), server, code)
		}
		fmt.Println("От прошлой установки осталась служба без файлов, убираю её...")
		err = removeService(s)
		s.Close()
		if err != nil {
			return err
		}
	}
	if exists(root) {
		fmt.Println("От прошлой установки осталась папка, убираю её...")
		if err := removeFiles(root); err != nil {
			return err
		}
	}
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
	if err := copyFile(self, exe); err != nil {
		return err
	}
	if err := enroll(device.Dir(data), server, code); err != nil {
		return err
	}
	// Шаги печатаются до выполнения: если антивирус оборвёт установщик, ошибки
	// не будет, и только последняя строка покажет, где он остановился.
	fmt.Println("Создаю службу...")
	config := mgr.Config{
		DisplayName: "Zontik: родительский контроль",
		Description: "Следит за временем за компьютером по правилам, которые задали родители.",
		StartType:   mgr.StartAutomatic,
	}
	s, err := m.CreateService(serviceName, exe, config)
	// Только что удалённая служба исчезает не сразу.
	for i := 0; errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) && i < 20; i++ {
		time.Sleep(500 * time.Millisecond)
		s, err = m.CreateService(serviceName, exe, config)
	}
	if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return errors.New("Windows ещё не убрала прежнюю службу Zontik: закройте окна «Службы» и «Диспетчер задач» и повторите команду; если не поможет, перезагрузите компьютер")
	}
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

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// reconnect подключает уже установленный Zontik к панели заново: после удаления
// компьютера из панели, переустановки сервера или смены его адреса. Учёт времени
// начинается с нуля, как у нового компьютера.
func reconnect(s *mgr.Service, exe string, dir device.Dir, server, code string) error {
	fmt.Println("Zontik на этом компьютере уже установлен, подключаю его к панели заново...")
	if err := stopService(s); err != nil {
		return err
	}
	// Заодно обновляем саму службу, если команду запустили из более нового комплекта.
	if self, err := os.Executable(); err == nil && !strings.EqualFold(self, exe) {
		if err := replaceFile(self, exe); err != nil {
			fmt.Println("Файл службы обновить не удалось, остаётся прежний:", err)
		}
	}
	err := enroll(dir, server, code)
	if err == nil {
		// Номера команд и событий у нового подключения свои. Со старым счётом агент
		// принял бы новые команды за уже выполненные.
		if rerr := os.Remove(dir.TimePath()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = rerr
		}
	}
	fmt.Println("Запускаю службу...")
	if serr := s.Start(); serr != nil {
		return errors.Join(err, serr)
	}
	if err != nil {
		return fmt.Errorf("подключить не удалось, служба работает с прежними настройками: %w", err)
	}
	fmt.Println("Готово: компьютер подключён заново, служба Zontik запущена.")
	return nil
}

// stopService останавливает службу и ждёт, пока она остановится.
func stopService(s *mgr.Service) error {
	st, err := s.Control(svc.Stop)
	if err != nil {
		if st, err = s.Query(); err != nil {
			return err
		}
	}
	for i := 0; st.State != svc.Stopped; i++ {
		if i == 60 {
			return errors.New("служба Zontik не останавливается, перезагрузите компьютер и повторите")
		}
		time.Sleep(500 * time.Millisecond)
		if st, err = s.Query(); err != nil {
			return err
		}
	}
	return nil
}

func removeService(s *mgr.Service) error {
	if err := stopService(s); err != nil {
		return err
	}
	return s.Delete()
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
		if !exists(root) {
			fmt.Println("Zontik на этом компьютере не установлен, удалять нечего.")
			return nil
		}
	} else if err != nil {
		return err
	} else {
		err = removeService(s)
		s.Close()
		if err != nil {
			return err
		}
	}
	if err := removeFiles(root); err != nil {
		return err
	}
	fmt.Println("Zontik удалён.")
	return nil
}

func removeFiles(root string) (err error) {
	// Антивирус отпускает файлы не сразу после остановки службы. Окна могли не успеть
	// закрыться вместе с ней, если служба только что запустилась.
	for i := 0; i < 30; i++ {
		killInside(root)
		if err = os.RemoveAll(root); err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("папка %s занята; закройте открытые в ней окна или перезагрузите компьютер и повторите команду: %w", root, err)
}

// killInside завершает программы, запущенные из папки root: пока они работают,
// удалить её нельзя.
func killInside(root string) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	prefix := strings.ToLower(root) + `\`
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == 0 || e.ProcessID == windows.GetCurrentProcessId() {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, e.ProcessID)
		if err != nil {
			continue
		}
		path := make([]uint16, 1024)
		n := uint32(len(path))
		if windows.QueryFullProcessImageName(h, 0, &path[0], &n) == nil && strings.HasPrefix(strings.ToLower(windows.UTF16ToString(path[:n])), prefix) {
			windows.TerminateProcess(h, 1)
			windows.WaitForSingleObject(h, 5000)
		}
		windows.CloseHandle(h)
	}
}

// status показывает то, о чём первым делом спрашивают, когда что-то не работает.
func status() error {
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
	if err != nil {
		fmt.Println("Служба: не установлена")
		if exists(root) {
			fmt.Println("Папка", root, "осталась от прошлой установки: команда install уберёт её сама.")
		}
		return nil
	}
	defer s.Close()
	state := "остановлена"
	if st, err := s.Query(); err == nil && st.State == svc.Running {
		state = "работает"
	}
	fmt.Println("Служба:", state)
	dir := device.Dir(filepath.Join(root, "data"))
	if cfg, err := dir.LoadConfig(); err == nil {
		fmt.Println("Сервер:", cfg.Server)
	} else {
		fmt.Println("Сервер: настройки не читаются:", err)
	}
	if st, err := dir.LoadState(); err == nil {
		fmt.Println("Версия агента:", st.Current)
	}
	log, err := os.ReadFile(dir.LogPath())
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(string(log), "\r\n"), "\n")
	fmt.Println("Последние строки лога", dir.LogPath()+":")
	for _, l := range lines[max(0, len(lines)-12):] {
		fmt.Println(" ", strings.TrimRight(l, "\r"))
	}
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

// replaceFile заменяет файл службы. Сначала новый файл кладётся рядом: если копия
// оборвётся, прежний останется целым.
func replaceFile(from, to string) error {
	tmp := to + ".new"
	os.Remove(tmp)
	if err := copyFile(from, tmp); err != nil {
		return err
	}
	var err error
	// Антивирус может на мгновение придержать файл.
	for i := 0; i < 20; i++ {
		if err = os.Rename(tmp, to); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	os.Remove(tmp)
	return err
}
