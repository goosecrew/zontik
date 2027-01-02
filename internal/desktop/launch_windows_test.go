package desktop

import (
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/session"
	"github.com/goosecrew/zontik/internal/testdir"
)

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	procSendMessage = user32.NewProc("SendMessageW")
	procGetText     = user32.NewProc("GetWindowTextW")
	procOpenDesktop = user32.NewProc("OpenDesktopW")
	procSetDesktop  = user32.NewProc("SetThreadDesktop")
	procGetDesktop  = user32.NewProc("GetThreadDesktop")
	procCloseDesk   = user32.NewProc("CloseDesktop")
)

// onLock выполняет f на столе блокировки: окна другого стола не видны и не
// принимают сообщений. Если стола нет, возвращает false.
func onLock(pid uint32, f func()) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	name, _ := windows.UTF16PtrFromString(fmt.Sprint("zontik-lock-", pid))
	desk, _, _ := procOpenDesktop.Call(uintptr(unsafe.Pointer(name)), 0, 0, 0x10000000)
	if desk == 0 {
		return false
	}
	defer procCloseDesk.Call(desk)
	old, _, _ := procGetDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	if ok, _, _ := procSetDesktop.Call(desk); ok == 0 {
		return false
	}
	defer procSetDesktop.Call(old)
	f()
	return true
}

// controls перечисляет окна процесса на столе этого потока: текст → handle.
func controls(pid uint32) map[string]windows.HWND {
	out := map[string]windows.HWND{}
	add := syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		var class, text [200]uint16
		windows.GetClassName(h, &class[0], int32(len(class)))
		procGetText.Call(uintptr(h), uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
		name := windows.UTF16ToString(text[:])
		if c := windows.UTF16ToString(class[:]); len(c) > 20 && c[:20] == "WindowsForms10.EDIT." {
			name = "<код>"
		}
		if name != "" {
			out[name] = h
		}
		return 1
	})
	top := syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		var p uint32
		windows.GetWindowThreadProcessId(h, &p)
		if p == pid && windows.IsWindowVisible(h) {
			windows.EnumChildWindows(h, add, nil)
		}
		return 1
	})
	windows.EnumWindows(top, nil)
	return out
}

func myself(t *testing.T) session.Session {
	t.Helper()
	if _, err := bin.ReadFile("bin/zontik-ui.exe"); err != nil {
		t.Skip("окна не собраны: go run ./cmd/zontik-release ui")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return session.Session{ID: ownSession(), SID: user.User.Sid.String(), Name: "Тест"}
}

// Окна должны подключаться и с теми урезанными правами, которые даёт служба.
func TestScreenConnectsWithServiceAccess(t *testing.T) {
	me := myself(t)
	exe, err := extract(testdir.New(t))
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString(pipeAccess(me.SID))
	if err != nil {
		t.Fatal(err)
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	name := "zontik-" + rand.Text()
	path, _ := windows.UTF16PtrFromString(`\\.\pipe\` + name)
	h, err := windows.CreateNamedPipe(path, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE, 0, 2, 4096, 4096, 0, &sa)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := windows.CreateNamedPipe(path, windows.PIPE_ACCESS_DUPLEX, 0, 2, 4096, 4096, 0, nil); err != windows.ERROR_ACCESS_DENIED {
		t.Errorf("пользователь смог создать второй канал: %v", err)
	}
	process, _, err := start(me, []string{exe, "-pipe", name, "-offscreen"})
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	watchdog := time.AfterFunc(20*time.Second, func() { windows.TerminateProcess(process, 9) })
	defer watchdog.Stop()
	if err := windows.ConnectNamedPipe(h, nil); err != nil && err != windows.ERROR_PIPE_CONNECTED {
		t.Fatal(err)
	}
	buf := make([]byte, 200)
	var n uint32
	if err := windows.ReadFile(h, buf, &n, nil); err != nil || !strings.Contains(string(buf[:n]), `"idle"`) {
		t.Errorf("первое сообщение: %q, %v", buf[:n], err)
	}
	windows.CloseHandle(h)
	if r, _ := windows.WaitForSingleObject(process, 5000); r != windows.WAIT_OBJECT_0 {
		t.Error("окна не закрылись вместе с каналом")
	}
}

// Настоящая программа, настоящий канал, настоящие поля. Стол блокировки создаётся,
// но на экран не выводится, поэтому человеку за компьютером тест не мешает.
func TestRealScreen(t *testing.T) {
	me := myself(t)
	k := keeperFor(t, me.SID, closedNow())
	k.Tick(time.Now(), []session.Session{me})

	dir := testdir.New(t)
	var w *window
	m := New(k, slog.New(slog.NewTextHandler(t.Output(), nil)), func(s session.Session) (io.ReadWriteCloser, error) {
		c, err := launch(dir, s, "-offscreen")
		if err == nil {
			w = c.(*window)
		}
		return c, err
	})
	list := []session.Session{me}
	m.Update(time.Now(), list)
	eventually(t, "запуск", func() bool { return m.running(me.ID) })
	pid, err := windows.GetProcessId(w.process)
	if err != nil {
		t.Fatal(err)
	}
	has := func(text string) func() bool {
		return func() bool {
			m.Update(time.Now(), list)
			found := false
			onLock(pid, func() { _, found = controls(pid)[text] })
			return found
		}
	}
	enter := func(code string) {
		onLock(pid, func() {
			c := controls(pid)
			text, _ := windows.UTF16PtrFromString(code)
			procSendMessage.Call(uintptr(c["<код>"]), 0x000C, 0, uintptr(unsafe.Pointer(text))) // WM_SETTEXT
			procSendMessage.Call(uintptr(c["Продлить"]), 0x00F5, 0, 0)                          // BM_CLICK
		})
	}

	eventually(t, "блокировка", has("Сейчас компьютер закрыт"))
	enter("000000")
	eventually(t, "ошибка", has("Неверный код. Осталось попыток: 4."))
	enter(code)
	eventually(t, "разблокировка", func() bool { return !has("Сейчас компьютер закрыт")() })
	if onLock(pid, func() {}) {
		t.Error("стол блокировки остался после разблокировки")
	}
	if v, _ := k.View(me.SID, time.Now()); v.State != rules.Extended || v.Remaining < 29*time.Minute {
		t.Errorf("после кода: %+v", v)
	}
	if err := k.Lock(1, me.SID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "блокировка из панели", has("Компьютер закрыли родители"))
	k.Lock(2, me.SID, false, time.Now())
	eventually(t, "остались запрещённые часы", has("Сейчас компьютер закрыт"))
	eventually(t, "данные о простое", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return time.Since(m.screens[me.ID].idleAt) < idleFresh
	})

	m.Close()
	select {
	case <-w.exited:
	case <-time.After(5 * time.Second):
		t.Error("окна не закрылись вслед за агентом")
	}
}
