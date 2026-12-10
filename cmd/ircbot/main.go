// Command ircbot runs the IRC bot.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"ircbot/internal/bot"
	"ircbot/internal/config"
	"ircbot/internal/control"
)

func main() {
	configPath := flag.String("config", "config.toml", "path to the configuration file")
	flag.Parse()

	if err := run(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, "ircbot:", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, warnings, err := config.Load(configPath)
	if err != nil {
		return err
	}
	log := newLogger(cfg.Log)
	for _, w := range warnings {
		log.Warn("config: " + w)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b := bot.New(cfg, log, bot.LogHandler{Log: log.With("component", "channel")})

	ctlDone := make(chan error, 1)
	if cfg.Control.Enabled {
		srv := control.NewServer(cfg.Control.Socket, b, log.With("component", "control"))
		ln, err := srv.Listen()
		if err != nil {
			return fmt.Errorf("control socket: %w", err)
		}
		log.Info("control socket ready", "path", cfg.Control.Socket)
		go func() { ctlDone <- srv.Serve(ctx, ln) }()
	} else {
		close(ctlDone)
	}

	log.Info("starting", "channel", cfg.Channel.Name, "listen_only", cfg.Bot.ListenOnly)
	err = b.Run(ctx)
	stop()
	if cerr := <-ctlDone; cerr != nil {
		log.Warn("control socket stopped", "err", cerr)
	}
	log.Info("stopped")
	return err
}

func newLogger(c config.Log) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Level))
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}
