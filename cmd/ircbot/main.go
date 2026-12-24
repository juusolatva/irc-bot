// Command ircbot runs the IRC bot.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"syscall"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/config"
	"ircbot/internal/control"
)

func main() {
	configPath := flag.String("config", "config.toml", "path to the configuration file")
	flag.Parse()

	if err := run(context.Background(), *configPath); err != nil {
		fmt.Fprintln(os.Stderr, "ircbot:", err)
		os.Exit(1)
	}
}

// run runs the bot until parent is cancelled or the process gets SIGINT or
// SIGTERM.
func run(parent context.Context, configPath string) error {
	cfg, warnings, err := config.Load(configPath)
	if err != nil {
		return err
	}
	log := newLogger(cfg.Log)
	for _, w := range warnings {
		log.Warn("config: " + w)
	}

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	a := &app{path: configPath, cfg: cfg, log: log}
	a.chat = chat.New(cfg.Chat, cfg.LLM, log.With("component", "chat"))
	a.bot = bot.New(cfg, log, bot.LogHandler{Log: log.With("component", "channel")}, a.chat)

	a.chat.WarmUp(ctx)
	go a.reloadOnSIGHUP(ctx)

	ctlDone := make(chan error, 1)
	if cfg.Control.Enabled {
		srv := control.NewServer(cfg.Control.Socket, a, log.With("component", "control"))
		ln, err := srv.Listen()
		if err != nil {
			return fmt.Errorf("control socket: %w", err)
		}
		log.Info("control socket ready", "path", cfg.Control.Socket)
		go func() { ctlDone <- srv.Serve(ctx, ln) }()
	} else {
		close(ctlDone)
	}

	log.Info("starting", "channel", cfg.Channel.Name, "listen_only", cfg.Bot.ListenOnly,
		"chat", cfg.Chat.Enabled, "model", a.chat.Status().Model)
	err = a.bot.Run(ctx)
	stop()
	if cerr := <-ctlDone; cerr != nil {
		log.Warn("control socket stopped", "err", cerr)
	}
	log.Info("stopped")
	return err
}

// app ties the bot and the chatbot together for the control interface.
type app struct {
	path string
	log  *slog.Logger
	bot  *bot.Bot
	chat *chat.Handler

	mu  sync.Mutex
	cfg *config.Config
}

func (a *app) Status() control.Status {
	cs := a.chat.Status()
	return control.Status{Bot: a.bot.Status(), Chat: &cs}
}

func (a *app) SystemPrompt() string { return a.chat.SystemPrompt() }

func (a *app) Say(text string) (string, error) { return a.bot.Say(text) }

func (a *app) SetListenOnly(on bool) { a.bot.SetListenOnly(on) }

func (a *app) SetChatEnabled(ctx context.Context, on bool) error {
	a.mu.Lock()
	noBackends := len(a.cfg.LLM.Backends) == 0
	a.mu.Unlock()
	if on && noBackends {
		return errors.New("no [[llm.backend]] configured; add one and reload")
	}
	a.chat.SetEnabled(on)
	if on {
		a.chat.WarmUp(ctx)
	}
	return nil
}

// Reload re-reads the config file and applies the [chat] and [llm]
// sections (including the persona and instructions). Other sections need a restart,
// which would also mean reconnecting to IRC.
func (a *app) Reload(ctx context.Context) error {
	cfg, warnings, err := config.Load(a.path)
	if err != nil {
		a.log.Error("reload failed; keeping the current settings", "err", err)
		return err
	}
	for _, w := range warnings {
		a.log.Warn("config: " + w)
	}

	a.mu.Lock()
	old := a.cfg
	a.cfg = cfg
	a.mu.Unlock()

	a.chat.Reconfigure(cfg.Chat, cfg.LLM)
	a.chat.WarmUp(ctx)
	a.log.Info("reloaded chat and llm settings", "chat", cfg.Chat.Enabled, "model", a.chat.Status().Model)

	for name, pair := range map[string][2]any{
		"server": {old.Server, cfg.Server}, "identity": {old.Identity, cfg.Identity},
		"channel": {old.Channel, cfg.Channel}, "bot": {old.Bot, cfg.Bot},
		"flood": {old.Flood, cfg.Flood}, "privacy": {old.Privacy, cfg.Privacy},
		"control": {old.Control, cfg.Control}, "log": {old.Log, cfg.Log},
	} {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			a.log.Warn("config section changed but needs a restart to take effect", "section", name)
		}
	}
	return nil
}

func (a *app) reloadOnSIGHUP(ctx context.Context) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
			a.log.Info("SIGHUP received, reloading")
			_ = a.Reload(ctx)
		}
	}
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
