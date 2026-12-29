package desktop

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/goosecrew/zontik/internal/session"
)

//go:embed bin
var bin embed.FS

const (
	connectTimeout = 30 * time.Second
	// exitGrace: сколько окнам даётся, чтобы закрыться самим.
	exitGrace = 2 * time.Second
)

var procPipeClient = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetNamedPipeClientProcessId")

// NewLauncher запускает окна из папки dir. Она должна быть доступна ребёнку на
// чтение и закрыта на запись.
func NewLauncher(dir string) Launcher {
	return func(s session.Session) (io.ReadWriteCloser, error) { return launch(dir, s) }
}

// extract кладёт exe на диск. Имя зависит от содержимого, поэтому обновлению не
// мешает ещё работающая старая версия.
func extract(dir string) (string, error) {
	exe, err := bin.ReadFile("bin/zontik-ui.exe")
	if err != nil {
		return "", errors.New("агент собран без окон")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	sum := sha256.Sum256(exe)
	name := "zontik-ui-" + hex.EncodeToString(sum[:6]) + ".exe"
	path := filepath.Join(dir, name)
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, exe) {
		return path, nil
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != name && strings.HasPrefix(e.Name(), "zontik-ui-") {
			os.Remove(filepath.Join(dir, e.Name())) // занятый файл удалится в другой раз
		}
	}
	return path, os.WriteFile(path, exe, 0o755)
}

func launch(dir string, s session.Session, args ...string) (io.ReadWriteCloser, error) {
	exe, err := extract(dir)
	if err != nil {
		return nil, err
	}
	pipe := "zontik-" + rand.Text()
	access := pipeAccess(s.SID)
	if ownSession() == s.ID {
		access = "D:P(A;;GA;;;" + s.SID + ")" // разработка: агент и есть этот пользователь
	}
	l, err := winio.ListenPipe(`\\.\pipe\`+pipe, &winio.PipeConfig{SecurityDescriptor: access})
	if err != nil {
		return nil, err
	}
	defer l.Close()
	process, pid, err := start(s, append([]string{exe, "-pipe", pipe}, args...))
	if err != nil {
		return nil, err
	}

	type accepted struct {
		conn net.Conn
		err  error
	}
	got := make(chan accepted, 1)
	go func() {
		c, err := l.Accept()
		got <- accepted{c, err}
	}()
	exited := make(chan struct{})
	go func() {
		windows.WaitForSingleObject(process, windows.INFINITE)
		close(exited)
	}()
	fail := func(err error) (io.ReadWriteCloser, error) {
		windows.TerminateProcess(process, 1)
		<-exited
		windows.CloseHandle(process)
		return nil, err
	}
	select {
	case a := <-got:
		if a.err != nil {
			return fail(a.err)
		}
		// Подключиться должна именно запущенная программа, а не чужая, которая
		// подсмотрела имя канала и хочет соврать про простой.
		if p, err := clientPID(a.conn); err != nil || p != pid {
			a.conn.Close()
			return fail(fmt.Errorf("к каналу подключился чужой процесс %d (%v)", p, err))
		}
		return &window{Conn: a.conn, process: process, exited: exited, done: make(chan struct{})}, nil
	case <-exited:
		return fail(errors.New("окна закрылись сразу после запуска"))
	case <-time.After(connectTimeout):
		return fail(errors.New("окна не вышли на связь"))
	}
}

// pipeAccess: пользователю можно читать и писать, но не создавать второй такой же
// канал, иначе его программа могла бы притвориться агентом.
func pipeAccess(sid string) string { return "D:P(A;;GA;;;SY)(A;;0x12019b;;;" + sid + ")" }

func ownSession() (id uint32) {
	windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &id)
	return id
}

func clientPID(c net.Conn) (uint32, error) {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("неизвестный тип канала")
	}
	var pid uint32
	if r, _, err := procPipeClient.Call(f.Fd(), uintptr(unsafe.Pointer(&pid))); r == 0 {
		return 0, err
	}
	return pid, nil
}

// start запускает программу в сеансе s от имени его пользователя.
func start(s session.Session, args []string) (windows.Handle, uint32, error) {
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return 0, 0, err
	}
	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)
	dir, err := windows.UTF16PtrFromString(filepath.Dir(args[0]))
	if err != nil {
		return 0, 0, err
	}
	si := windows.StartupInfo{Desktop: desktop}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation

	if ownSession() == s.ID {
		// Агент запущен без службы, для разработки.
		err = windows.CreateProcess(nil, line, nil, nil, false, 0, nil, dir, &si, &pi)
	} else {
		err = startAs(s, line, dir, &si, &pi)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("запуск окон: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, pi.ProcessId, nil
}

func startAs(s session.Session, line, dir *uint16, si *windows.StartupInfo, pi *windows.ProcessInformation) error {
	var token windows.Token
	if err := windows.WTSQueryUserToken(s.ID, &token); err != nil {
		return err
	}
	defer token.Close()
	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, token, false); err != nil {
		return err
	}
	defer windows.DestroyEnvironmentBlock(env)
	// Ребёнок может видеть этот процесс, но не завершить его и не вмешаться в него.
	// OW отнимает у владельца право поменять этот список.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x101000;;;" + s.SID + ")(A;;0x20000;;;OW)")
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	return windows.CreateProcessAsUser(token, nil, line, &sa, nil, false, windows.CREATE_UNICODE_ENVIRONMENT, env, dir, si, pi)
}

type window struct {
	net.Conn
	process windows.Handle
	exited  chan struct{}
	once    sync.Once
	done    chan struct{}
}

// Wait ждёт завершения окон после Close, не дольше exitGrace.
func (w *window) Wait() { <-w.done }

// Close просит окна закрыться, а зависшие завершает.
func (w *window) Close() error {
	var err error
	w.once.Do(func() {
		err = w.Conn.Close()
		go func() {
			select {
			case <-w.exited:
			case <-time.After(exitGrace):
				windows.TerminateProcess(w.process, 1)
				<-w.exited
			}
			windows.CloseHandle(w.process)
			close(w.done)
		}()
	})
	return err
}
