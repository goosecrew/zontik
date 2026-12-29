package agent

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procSendMessage = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSSendMessageW")

const mbInfoTopmost = 0x40 | 0x40000 | 0x10000 // ICONINFORMATION | TOPMOST | SETFOREGROUND

// ShowMessage показывает окно во всех активных сеансах. Служба не может рисовать
// окна сама, поэтому просит об этом Windows. Через timeout секунд окно закроется
// само, 0 означает «ждать нажатия».
func ShowMessage(text string, timeout uint32) error {
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil {
		return err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))

	title, _ := windows.UTF16FromString("Zontik")
	body, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	shown := 0
	var last error
	for _, s := range unsafe.Slice(sessions, count) {
		if s.State != windows.WTSActive {
			continue
		}
		var response uint32
		ok, _, e := procSendMessage.Call(0, uintptr(s.SessionID),
			uintptr(unsafe.Pointer(&title[0])), uintptr((len(title)-1)*2),
			uintptr(unsafe.Pointer(&body[0])), uintptr((len(body)-1)*2),
			mbInfoTopmost, uintptr(timeout), uintptr(unsafe.Pointer(&response)), 0)
		if ok == 0 {
			last = fmt.Errorf("сеанс %d: %w", s.SessionID, e)
			continue
		}
		shown++
	}
	if shown > 0 {
		return nil
	}
	if last != nil {
		return last
	}
	return errors.New("никто не вошёл в систему")
}
