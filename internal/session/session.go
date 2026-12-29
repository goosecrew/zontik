// Package session сообщает, кто сейчас сидит за компьютером.
package session

// Session: вошедший пользователь, чей экран сейчас показан.
type Session struct {
	ID        uint32
	SID, Name string
	// Logon: когда вошли в Windows, отличает один вход от другого. 0: неизвестно.
	Logon int64
	// Locked: экран заблокирован, время не идёт.
	Locked bool
	// Idle: давно не трогали мышь и клавиатуру. Служба этого не видит,
	// признак ставит пакет desktop.
	Idle bool
	// App и AppName: путь к exe и название программы на переднем плане. Их тоже
	// сообщает пакет desktop, пусто: неизвестно.
	App, AppName string
}
