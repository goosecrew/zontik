// zontik-agent запускается только из zontik-launcher.
package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"os"

	"github.com/goosecrew/zontik/internal/agent"
	"github.com/goosecrew/zontik/internal/desktop"
	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/session"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/timekeeper"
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

	dir := device.Dir(*data)
	keeper := timekeeper.Open(dir.TimePath(), log)
	screens := desktop.New(keeper, log, desktop.NewLauncher(dir.ScreenDir()))
	if cfg, err := dir.LoadConfig(); err == nil {
		screens.Panel = cfg.Server
	}
	screens.Version = version.Version
	message := func(text string) error { return agent.ShowMessage(text, 0) }
	if *dev {
		message = func(text string) error {
			log.Info("сообщение (режим разработки)", "text", text)
			return nil
		}
		screens = desktop.New(keeper, log, nil)
	}
	counted := make(chan struct{})
	go func() {
		defer close(counted)
		keeper.Run(ctx, screens.Sessions(session.Active), screens.Update)
		screens.Close()
	}()
	a := &agent.Agent{Dir: dir, Key: key, Version: version.Version, Log: log, Events: os.Stdout, Message: message, Time: keeper}
	err = a.Run(ctx)
	stop()
	<-counted // счётчик сохраняется на диск
	if err != nil {
		log.Error("агент завершился с ошибкой", "error", err)
		os.Exit(1)
	}
}
