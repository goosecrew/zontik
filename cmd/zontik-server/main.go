// zontik-server: веб-панель родителя и API для агентов.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/goosecrew/zontik/internal/rotlog"
	"github.com/goosecrew/zontik/internal/server"
	"github.com/goosecrew/zontik/internal/version"
)

func main() {
	log.SetFlags(log.LstdFlags)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet(command, flag.ExitOnError)
	data := fs.String("data", "data", "папка с базой данных")
	addr := fs.String("addr", "127.0.0.1:8080", "адрес, на котором слушать (:8080, чтобы открыть в локальную сеть)")
	releases := fs.String("releases", "releases", "папка с релизами агента")
	baseURL := fs.String("url", "http://localhost:8080", "адрес панели, как его видят другие компьютеры")
	logPath := fs.String("log", "", "файл журнала сервера, без него пишет на экран")
	fs.Parse(args)
	if *logPath != "" {
		f := &rotlog.File{Path: *logPath}
		if _, err := f.Write(nil); err != nil { // сразу видно, если писать некуда
			return err
		}
		defer f.Close()
		log.SetOutput(f)
	}

	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	store, err := server.OpenStore(filepath.Join(*data, "zontik.db"))
	if err != nil {
		return err
	}
	defer store.Close()

	switch command {
	case "set-password":
		password, err := readPassword()
		if err != nil {
			return err
		}
		if err := store.SetPassword(password); err != nil {
			return err
		}
		if err := store.Log("сервер", "", "Пароль панели изменён"); err != nil {
			return err
		}
		fmt.Println("Пароль сохранён.")
		return nil
	case "serve":
	default:
		return fmt.Errorf("неизвестная команда %q: есть serve и set-password", command)
	}

	app, err := server.New(store, server.Releases(*releases), *baseURL)
	if err != nil {
		return err
	}
	if !store.HasPassword() {
		log.Print("пароль не задан: выполните zontik-server set-password")
	}
	srv := &http.Server{Addr: *addr, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("сервер %s слушает %s, панель: %s", version.Version, *addr, *baseURL)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			err = nil
		}
		return line, err
	}
	fmt.Print("Новый пароль: ")
	first, err := term.ReadPassword(fd)
	if err != nil {
		return "", err
	}
	fmt.Print("\nЕщё раз: ")
	second, err := term.ReadPassword(fd)
	fmt.Println()
	if err == nil && string(first) != string(second) {
		err = errors.New("пароли не совпали")
	}
	return string(first), err
}
