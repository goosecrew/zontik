// zontik-agent запускается только из zontik-launcher.
package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"os"

	"github.com/goosecrew/zontik/internal/agent"
	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/version"
)

func main() {
	data := flag.String("data", "", "папка с данными")
	dev := flag.Bool("dev", false, "только писать команды в лог, ничего не показывая на экране")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	key, err := signing.EmbeddedKey()
	if err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
	// Launcher закрывает stdin, когда просит завершиться или умирает сам.
	ctx, stop := context.WithCancel(context.Background())
	go func() {
		io.Copy(io.Discard, os.Stdin)
		stop()
	}()

	message := func(text string) error { return agent.ShowMessage(text, 0) }
	if *dev {
		message = func(text string) error {
			log.Info("сообщение (режим разработки)", "text", text)
			return nil
		}
	}
	a := &agent.Agent{Dir: device.Dir(*data), Key: key, Version: version.Version, Log: log, Events: os.Stdout, Message: message}
	if err := a.Run(ctx); err != nil {
		log.Error("агент завершился с ошибкой", "error", err)
		os.Exit(1)
	}
}
