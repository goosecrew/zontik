package session

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procQuerySession = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

const (
	wtsUserName      = 5
	wtsDomainName    = 7
	wtsSessionInfoEx = 25

	flagLocked = 0 // WTS_SESSIONSTATE_LOCK
)

// sessionInfoEx повторяет начало WTSINFOEXW: дальше нам ничего не нужно.
// Пропущены WinStationName, UserName и DomainName.
type sessionInfoEx struct {
	Level        uint32
	_            uint32
	SessionID    uint32
	SessionState uint32
	SessionFlags int32
	_            [33 + 21 + 18]uint16
	LogonTime    int64
}

func query(id, class uint32, use func(p unsafe.Pointer, size uint32)) error {
	var buf unsafe.Pointer
	var size uint32
	ok, _, err := procQuerySession.Call(0, uintptr(id), uintptr(class), uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return err
	}
	defer windows.WTSFreeMemory(uintptr(buf))
	use(buf, size)
	return nil
}

func queryString(id, class uint32) (s string, err error) {
	err = query(id, class, func(p unsafe.Pointer, _ uint32) { s = windows.UTF16PtrToString((*uint16)(p)) })
	return s, err
}

// Active перечисляет сеансы на экране. Пользователь, переключившийся на другую
// учётную запись, сюда не попадает.
func Active() ([]Session, error) {
	var list *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &list, &count); err != nil {
		return nil, err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))

	var out []Session
	var errs []error
	for _, info := range unsafe.Slice(list, count) {
		if info.State != windows.WTSActive {
			continue
		}
		s, err := read(info.SessionID)
		if err != nil {
			errs = append(errs, err)
		} else if s.Name != "" { // пустое имя: экран входа в Windows
			out = append(out, s)
		}
	}
	return out, errors.Join(errs...)
}

func read(id uint32) (Session, error) {
	name, err := queryString(id, wtsUserName)
	if err != nil || name == "" {
		return Session{}, err
	}
	domain, err := queryString(id, wtsDomainName)
	if err != nil {
		return Session{}, err
	}
	sid, _, _, err := windows.LookupSID("", domain+`\`+name)
	if err != nil {
		return Session{}, err
	}
	s := Session{ID: id, SID: sid.String(), Name: name}
	err = query(id, wtsSessionInfoEx, func(p unsafe.Pointer, size uint32) {
		if size >= uint32(unsafe.Sizeof(sessionInfoEx{})) {
			info := (*sessionInfoEx)(p)
			s.Locked, s.Logon = info.SessionFlags == flagLocked, info.LogonTime
		}
	})
	return s, err
}
