// Package protocol описывает JSON-сообщения между агентом и сервером.
package protocol

import (
	"github.com/goosecrew/zontik/internal/rules"
	"github.com/goosecrew/zontik/internal/signing"
)

type EnrollRequest struct {
	Code     string `json:"code"`
	Hostname string `json:"hostname"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
}

type EnrollResponse struct {
	DeviceID string         `json:"device_id"`
	Token    string         `json:"token"`
	Release  signing.Signed `json:"release"`
}

type SyncRequest struct {
	Version  string `json:"version"`
	Hostname string `json:"hostname"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	// Blocked: версии, которые launcher несколько раз откатил.
	Blocked []string        `json:"blocked,omitempty"`
	Results []CommandResult `json:"results,omitempty"`
	Users   []UserReport    `json:"users,omitempty"`
	Events  []AgentEvent    `json:"events,omitempty"`
	Days    []DayReport     `json:"days,omitempty"`
}

// DayReport: время пользователя за один день. Текущий день приходит с каждым
// запросом, завершённые (Final), пока сервер их не примет.
type DayReport struct {
	SID           string   `json:"sid,omitempty"`
	Day           string   `json:"day"` // 2026-12-29
	Final         bool     `json:"final,omitempty"`
	ActiveSeconds int64    `json:"active,omitempty"`
	ExtraSeconds  int64    `json:"extra,omitempty"`
	IdleSeconds   int64    `json:"idle,omitempty"`
	Apps          []DayApp `json:"apps,omitempty"`
}

type DayApp struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Seconds int64  `json:"seconds"`
}

// AgentEvent: запись для журнала. Номера растут, поэтому повторно присланное
// событие сервер узнаёт и пропускает.
type AgentEvent struct {
	ID   int64  `json:"id"`
	Time int64  `json:"time"`
	Text string `json:"text"`
}

// UserReport: учётная запись Windows, замеченная на компьютере.
type UserReport struct {
	SID  string `json:"sid"`
	Name string `json:"name"`
	// Present: сидит за компьютером прямо сейчас.
	Present bool `json:"present"`
	// Остальное заполнено, только если пользователь под контролем.
	State rules.State `json:"state,omitempty"`
	// Locked: компьютер закрыт из панели. При продлении State этого не показывает.
	Locked        bool  `json:"locked,omitempty"`
	ActiveSeconds int64 `json:"active_seconds,omitempty"`
	ExtraSeconds  int64 `json:"extra_seconds,omitempty"`
	// RemainingSeconds: до блокировки, -1 означает «без ограничений».
	RemainingSeconds int64 `json:"remaining_seconds,omitempty"`
	// Apps: программы, которыми сегодня пользовались, и все ограниченные.
	Apps []AppReport `json:"apps,omitempty"`
}

type AppReport struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// Active: окно программы сейчас на переднем плане.
	Active bool `json:"active,omitempty"`
	// UsedSeconds: всё время за сегодня, вместе с продлениями.
	UsedSeconds int64 `json:"used_seconds,omitempty"`
	// Остальное заполнено, только если программа ограничена.
	State            rules.State `json:"state,omitempty"`
	RemainingSeconds int64       `json:"remaining_seconds,omitempty"`
}

// UserRules: настройки пользователя под контролем.
type UserRules struct {
	SID string `json:"sid"`
	rules.Settings
	Apps []rules.App `json:"apps,omitempty"`
}

type SyncResponse struct {
	PollSeconds int             `json:"poll_seconds"`
	Commands    []Command       `json:"commands,omitempty"`
	Update      *signing.Signed `json:"update,omitempty"`
	// Rules: полный список. nil означает «сервер про правила ничего не сказал».
	Rules []UserRules `json:"rules"`
	// CodeHash: bcrypt родительского кода, пусто, если код не задан. Имеет смысл
	// только вместе с Rules.
	CodeHash string `json:"code_hash,omitempty"`
}

const (
	CommandMessage   = "message"
	CommandExtend    = "extend"
	CommandExtendApp = "extend_app"
	CommandLock      = "lock"
	CommandUnlock    = "unlock"
)

type Command struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// SID: чья учётная запись. Minutes: на сколько продлить время.
	SID     string `json:"sid,omitempty"`
	Minutes int    `json:"minutes,omitempty"`
	// App и Grant: какой программе и сколько, для CommandExtendApp.
	App   string       `json:"app,omitempty"`
	Grant *rules.Grant `json:"grant,omitempty"`
}

type CommandResult struct {
	ID    int64  `json:"id"`
	Error string `json:"error,omitempty"`
}
