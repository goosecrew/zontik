// Package protocol описывает JSON-сообщения между агентом и сервером.
package protocol

import "github.com/goosecrew/zontik/internal/signing"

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
}

type SyncResponse struct {
	PollSeconds int             `json:"poll_seconds"`
	Commands    []Command       `json:"commands,omitempty"`
	Update      *signing.Signed `json:"update,omitempty"`
}

const CommandMessage = "message"

type Command struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type CommandResult struct {
	ID    int64  `json:"id"`
	Error string `json:"error,omitempty"`
}
