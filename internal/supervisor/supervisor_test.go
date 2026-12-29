package supervisor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/testdir"
)

// Тестовый бинарник играет роль агента: его копии лежат в папках версий, а
// поведение зависит от номера версии.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == device.AgentExe {
		fakeAgent(filepath.Base(filepath.Dir(os.Args[0])))
		return
	}
	os.Exit(m.Run())
}

const (
	good      = "2.0.0"
	crashing  = "3.0.0"
	silent    = "4.0.0"
	shortLive = "5.0.0"
)

func fakeAgent(v string) {
	switch v {
	case crashing:
		os.Exit(1)
	case silent:
	case shortLive:
		fmt.Println("healthy")
		time.Sleep(20 * time.Millisecond)
		os.Exit(1)
	default:
		fmt.Println("healthy")
		if next, err := os.ReadFile("offer"); err == nil {
			fmt.Println("staged", string(next))
		}
	}
	io.Copy(io.Discard, os.Stdin)
}

type fixture struct {
	dir device.Dir
	key ed25519.PrivateKey
	sup *Supervisor
}

func setup(t *testing.T, offer string, versions ...string) fixture {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(nil)
	f := fixture{dir: device.Dir(testdir.New(t)), key: key}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(exe)
	for _, v := range versions {
		s, err := signing.Sign(key, signing.Manifest{Name: signing.AgentName, Version: v, OS: runtime.GOOS, Arch: runtime.GOARCH, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(exe))})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.dir.Install(pub, s, func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(exe)), nil }); err != nil {
			t.Fatal(err)
		}
	}
	if offer != "" {
		if err := os.WriteFile(filepath.Join(string(f.dir), "offer"), []byte(offer), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.dir.SaveState(device.State{Current: versions[0]}); err != nil {
		t.Fatal(err)
	}
	f.sup = New(f.dir, pub, slog.New(slog.NewTextHandler(t.Output(), nil)), io.Discard)
	f.sup.HealthTimeout, f.sup.Stable = 1500*time.Millisecond, 300*time.Millisecond
	f.sup.StopTimeout, f.sup.Backoff, f.sup.MaxBackoff = 2*time.Second, 10*time.Millisecond, 50*time.Millisecond
	return f
}

// runUntil крутит супервизор, пока состояние не станет нужным.
func (f fixture) runUntil(t *testing.T, want func(device.State) bool) device.State {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.sup.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}()
	var st device.State
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if s, err := f.dir.LoadState(); err == nil {
			if st = s; want(st) {
				return st
			}
		}
	}
	t.Fatalf("не дождались, состояние: %+v", st)
	return st
}

func TestUpdateAccepted(t *testing.T) {
	t.Parallel()
	f := setup(t, good, "1.0.0", good)
	st := f.runUntil(t, func(s device.State) bool { return s.Current == good })
	if st.Previous != "1.0.0" || st.Trial != "" || len(st.Attempts) != 0 {
		t.Errorf("состояние после обновления: %+v", st)
	}
}

func TestBadUpdateRolledBack(t *testing.T) {
	for name, v := range map[string]string{"падает сразу": crashing, "молчит": silent, "падает после связи": shortLive} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, v, "1.0.0", v)
			st := f.runUntil(t, func(s device.State) bool { return s.Attempts[v] == device.MaxAttempts && s.Trial == "" })
			if st.Current != "1.0.0" {
				t.Errorf("работает %s вместо прежней версии", st.Current)
			}
			if b := st.Blocked(); len(b) != 1 || b[0] != v {
				t.Errorf("заблокировано %v", b)
			}
		})
	}
}

func TestStopDuringTrialIsNotAFailure(t *testing.T) {
	t.Parallel()
	f := setup(t, "", "1.0.0", silent)
	f.sup.HealthTimeout = time.Minute
	f.dir.SaveState(device.State{Current: "1.0.0", Trial: silent})
	f.runUntil(t, func(s device.State) bool { return s.Attempts[silent] == 1 })
	st, err := f.dir.LoadState()
	if err != nil || st.Attempts[silent] != 0 || st.Trial != silent {
		t.Errorf("после выключения: %+v, %v", st, err)
	}
}

func TestDowngradeAndTamperedRejected(t *testing.T) {
	t.Parallel()
	f := setup(t, "", "1.0.0", "0.9.0", good)
	st := device.State{Current: "1.0.0"}
	if f.sup.acceptable(st, "0.9.0", "1.0.0") {
		t.Error("принята старая версия")
	}
	if !f.sup.acceptable(st, good, "1.0.0") {
		t.Error("не принята исправная версия")
	}
	exe, err := os.OpenFile(f.dir.AgentPath(good), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	exe.WriteString("x")
	exe.Close()
	if f.sup.acceptable(st, good, "1.0.0") {
		t.Error("принят подменённый файл")
	}
}

func TestDamagedCurrentFallsBack(t *testing.T) {
	t.Parallel()
	f := setup(t, "", good, "1.0.0")
	if err := os.Truncate(f.dir.AgentPath(good), 10); err != nil {
		t.Fatal(err)
	}
	st := device.State{Current: good, Previous: "1.0.0"}
	if v, trial, err := f.sup.choose(&st); err != nil || v != "1.0.0" || trial {
		t.Errorf("choose = %s, %v, %v", v, trial, err)
	}
}
