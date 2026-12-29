// Package signing подписывает и проверяет описания релизов агента.
//
// Закрытый ключ есть только у разработчика. На сервере его нет, поэтому даже
// взломанный сервер не заставит агент запустить чужой код.
package signing

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"

	"github.com/goosecrew/zontik/internal/version"
)

const (
	domain    = "zontik-release-v1\n"
	AgentName = "zontik-agent"
)

// PublicKey (base64) подставляется при сборке через -ldflags.
var PublicKey string

// Manifest описывает один исполняемый файл релиза.
type Manifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

// Signed хранит ровно те байты, которые были подписаны.
type Signed struct {
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

func Sign(key ed25519.PrivateKey, m Manifest) (Signed, error) {
	payload, err := json.Marshal(m)
	if err != nil {
		return Signed{}, err
	}
	return Signed{payload, ed25519.Sign(key, append([]byte(domain), payload...))}, nil
}

// Open проверяет подпись и то, что релиз предназначен для этой платформы.
func Open(pub ed25519.PublicKey, s Signed) (Manifest, error) {
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, append([]byte(domain), s.Payload...), s.Signature) {
		return Manifest{}, errors.New("подпись релиза неверна")
	}
	m, err := s.Unverified()
	if err != nil {
		return Manifest{}, err
	}
	if m.Name != AgentName || m.OS != runtime.GOOS || m.Arch != runtime.GOARCH {
		return Manifest{}, fmt.Errorf("релиз не для этой платформы: %s %s/%s", m.Name, m.OS, m.Arch)
	}
	return m, nil
}

// Unverified читает описание без проверки подписи. Годится только для показа и
// выбора релиза на сервере, но не для запуска.
func (s Signed) Unverified() (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(s.Payload, &m); err != nil {
		return m, err
	}
	if !version.Valid(m.Version) || m.Size <= 0 {
		return m, errors.New("некорректное описание релиза")
	}
	return m, nil
}

// EmbeddedKey возвращает открытый ключ, вшитый при сборке.
func EmbeddedKey() (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(PublicKey)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("в сборке нет ключа проверки обновлений: собирайте через zontik-release")
	}
	return b, nil
}
