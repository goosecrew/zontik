// Package device описывает файлы Zontik на компьютере ребёнка:
//
//	config.json                       адрес сервера и токен
//	state.json                        какая версия запущена (пишет только launcher)
//	time.json                         правила и потраченное время (пишет только агент)
//	versions/<версия>/zontik-agent.exe
//	versions/<версия>/manifest.json   подписанное описание
package device

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/version"
)

const (
	AgentExe     = "zontik-agent.exe"
	ManifestFile = "manifest.json"
	// MaxAttempts: после стольких неудачных запусков версия блокируется.
	MaxAttempts = 3
)

type Dir string

type Config struct {
	Server   string `json:"server"`
	DeviceID string `json:"device_id"`
	Token    string `json:"token"`
}

type State struct {
	Current  string         `json:"current"`
	Previous string         `json:"previous,omitempty"`
	Trial    string         `json:"trial,omitempty"`
	Attempts map[string]int `json:"attempts,omitempty"`
}

func (s State) Blocked() []string {
	var out []string
	for v, n := range s.Attempts {
		if n >= MaxAttempts {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func (d Dir) path(parts ...string) string {
	return filepath.Join(append([]string{string(d)}, parts...)...)
}

func (d Dir) TimePath() string { return d.path("time.json") }

// ScreenDir: программа с окнами. Её запускает ребёнок, а папка данных для него
// закрыта, поэтому она лежит рядом.
func (d Dir) ScreenDir() string {
	return filepath.Join(filepath.Dir(filepath.Clean(string(d))), "screen")
}
func (d Dir) LogPath() string            { return d.path("zontik.log") }
func (d Dir) VersionDir(v string) string { return d.path("versions", v) }
func (d Dir) AgentPath(v string) string  { return d.path("versions", v, AgentExe) }

func (d Dir) LoadConfig() (c Config, err error) { return c, ReadJSON(d.path("config.json"), &c) }
func (d Dir) SaveConfig(c Config) error         { return WriteJSON(d.path("config.json"), c) }
func (d Dir) LoadState() (s State, err error)   { return s, ReadJSON(d.path("state.json"), &s) }
func (d Dir) SaveState(s State) error           { return WriteJSON(d.path("state.json"), s) }

// Verify проверяет подпись и содержимое установленной версии.
func (d Dir) Verify(pub ed25519.PublicKey, v string) error {
	if !version.Valid(v) {
		return fmt.Errorf("некорректная версия %q", v)
	}
	return verifyDir(pub, d.VersionDir(v), v)
}

func verifyDir(pub ed25519.PublicKey, dir, v string) error {
	var s signing.Signed
	if err := ReadJSON(filepath.Join(dir, ManifestFile), &s); err != nil {
		return err
	}
	m, err := signing.Open(pub, s)
	if err != nil {
		return err
	}
	if m.Version != v {
		return fmt.Errorf("в каталоге версии %s лежит %s", v, m.Version)
	}
	f, err := os.Open(filepath.Join(dir, AgentExe))
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
		return errors.New("контрольная сумма агента не совпала")
	}
	return nil
}

// Install скачивает релиз во временный каталог, проверяет его и только потом
// ставит на место. Подпись проверяется ещё до скачивания.
func (d Dir) Install(pub ed25519.PublicKey, s signing.Signed, download func(version string) (io.ReadCloser, error)) (string, error) {
	m, err := signing.Open(pub, s)
	if err != nil {
		return "", err
	}
	if d.Verify(pub, m.Version) == nil {
		return m.Version, nil
	}
	if err := os.MkdirAll(d.path("versions"), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(d.path("versions"), ".download-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	body, err := download(m.Version)
	if err != nil {
		return "", err
	}
	defer body.Close()
	f, err := os.OpenFile(filepath.Join(tmp, AgentExe), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, io.LimitReader(body, m.Size+1))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if err := WriteJSON(filepath.Join(tmp, ManifestFile), s); err != nil {
		return "", err
	}
	if err := verifyDir(pub, tmp, m.Version); err != nil {
		return "", err
	}
	if err := os.RemoveAll(d.VersionDir(m.Version)); err != nil {
		return "", err
	}
	return m.Version, os.Rename(tmp, d.VersionDir(m.Version))
}

// Prune удаляет все версии, кроме перечисленных.
func (d Dir) Prune(keep ...string) error {
	entries, err := os.ReadDir(d.path("versions"))
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, v := range keep {
		kept[v] = true
	}
	var errs []error
	for _, e := range entries {
		if !kept[e.Name()] {
			errs = append(errs, os.RemoveAll(d.path("versions", e.Name())))
		}
	}
	return errors.Join(errs...)
}

func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// WriteJSON заменяет файл атомарно, чтобы выключение питания его не испортило.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	// Антивирус может на мгновение придержать файл, поэтому пробуем несколько раз.
	for i := 0; ; i++ {
		if err = os.Rename(f.Name(), path); err == nil || i == 5 {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
