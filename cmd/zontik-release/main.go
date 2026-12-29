// zontik-release создаёт ключ подписи и собирает подписанные релизы.
// Запускается только на машине разработчика.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/version"
)

const module = "github.com/goosecrew/zontik"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("укажите команду: keygen, ui или build -version 0.1.0")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet(args[0], flag.ExitOnError)
	keyPath := fs.String("key", filepath.Join(home, ".zontik", "signing.key"), "закрытый ключ подписи")
	v := fs.String("version", "", "версия релиза, например 0.1.0")
	out := fs.String("out", "releases", "папка релизов агента")
	dist := fs.String("dist", "dist", "куда положить zontik-launcher.exe")
	fs.Parse(args[1:])

	switch args[0] {
	case "keygen":
		return keygen(*keyPath)
	case "ui":
		return buildUI()
	case "build":
		return build(*keyPath, *v, *out, *dist)
	}
	return fmt.Errorf("неизвестная команда %q", args[0])
}

func keygen(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	// O_EXCL: существующий ключ не перезаписываем никогда.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(key.Seed()) + "\n")
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	fmt.Println("Ключ создан:", path)
	fmt.Println("Сделайте копию в надёжном месте: без него нельзя обновить уже установленные агенты.")
	return nil
}

func build(keyPath, v, out, dist string) error {
	if !version.Valid(v) {
		return errors.New("версия должна быть вида 0.1.0")
	}
	b, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("нет ключа подписи, сначала выполните keygen: %w", err)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("файл ключа повреждён")
	}
	key := ed25519.NewKeyFromSeed(seed)
	pub := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))

	dir := filepath.Join(out, v)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("релиз %s уже есть, выпустите новую версию", v)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(out, ".build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := buildUI(); err != nil {
		return err
	}
	agent := filepath.Join(tmp, device.AgentExe)
	if err := goBuild("./cmd/zontik-agent", agent, v, pub); err != nil {
		return err
	}
	if err := goBuild("./cmd/zontik-launcher", filepath.Join(dist, "zontik-launcher.exe"), v, pub); err != nil {
		return err
	}
	exe, err := os.ReadFile(agent)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(exe)
	signed, err := signing.Sign(key, signing.Manifest{
		Name: signing.AgentName, Version: v, OS: "windows", Arch: "amd64",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(exe)),
	})
	if err != nil {
		return err
	}
	if err := device.WriteJSON(filepath.Join(tmp, device.ManifestFile), signed); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	fmt.Println("Релиз агента:", dir)
	fmt.Println("Установщик:  ", filepath.Join(dist, "zontik-launcher.exe"))
	return nil
}

// buildUI собирает окна компилятором, встроенным в Windows. Агент забирает
// готовый exe внутрь себя, поэтому релиз остаётся одним файлом.
func buildUI() error {
	csc := filepath.Join(os.Getenv("WINDIR"), "Microsoft.NET", "Framework64", "v4.0.30319", "csc.exe")
	if _, err := os.Stat(csc); err != nil {
		return fmt.Errorf("окна собираются только на Windows с .NET Framework 4: %w", err)
	}
	tmp, err := os.MkdirTemp("", "zontik-ui-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	built := filepath.Join(tmp, "zontik-ui.exe")
	cmd := exec.Command(csc, "-nologo", "-codepage:65001", "-utf8output", "-target:winexe", "-optimize+", "-warnaserror+", "-warn:4",
		"-win32manifest:"+filepath.Join("ui", "app.manifest"), "-r:System.Web.Extensions.dll",
		"-out:"+built, filepath.Join("ui", "*.cs"))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	exe, err := os.ReadFile(built)
	if err != nil {
		return err
	}
	// Прошлую сборку может держать антивирус или облачный диск: ждём, пока отпустят.
	target := filepath.Join("internal", "desktop", "bin", "zontik-ui.exe")
	for i := 0; i < 20; i++ {
		if err = os.WriteFile(target, exe, 0o755); err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

func goBuild(pkg, out, v, pub string) error {
	ldflags := fmt.Sprintf("-s -w -X %s/internal/version.Version=%s -X %s/internal/signing.PublicKey=%s", module, v, module, pub)
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", out, pkg)
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
