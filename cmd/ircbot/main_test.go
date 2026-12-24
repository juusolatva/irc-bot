package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/config"
	"ircbot/internal/control"
	"ircbot/internal/irctest"
)

// backend is an LLM backend that is never contacted: it has no warm_up and
// the tests send no channel messages.
const backend = `
[[llm.backend]]
name = "fake"
base_url = "http://127.0.0.1:1/v1"
model = "m1"
`

// writeConfig writes a config for a bot on the given port, with extra
// appended, to path.
func writeConfig(t *testing.T, path string, port int, extra string) {
	t.Helper()
	content := fmt.Sprintf(`
[server]
host = "127.0.0.1"
port = %d
tls = false
[identity]
nick = "testbot"
[channel]
name = "#chan"
[bot]
listen_only = false
[privacy]
protect_system_identity = false # the test machine's names are unknown
[control]
socket = %q
`, port, filepath.Join(filepath.Dir(path), "c.sock")) + extra
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// configPath returns a path for a config file in a new directory. Unix socket
// paths are limited to ~108 bytes, so the directory name is short.
func configPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bot")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "config.toml")
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newTestApp loads the config at path into an app that isn't connected.
func newTestApp(t *testing.T, path string) (*app, *syncBuffer) {
	t.Helper()
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	a := &app{path: path, cfg: cfg, log: log, chat: chat.New(cfg.Chat, cfg.LLM, log)}
	a.bot = bot.New(cfg, log, a.chat)
	return a, logs
}

// call sends a control request and fails the test unless the outcome matches
// wantOK. It returns the result as JSON text.
func call(t *testing.T, socket string, req control.Request, wantOK bool) string {
	t.Helper()
	resp, err := control.Call(socket, req)
	if err != nil {
		t.Fatalf("%s: %v", req.Cmd, err)
	}
	if resp.OK != wantOK {
		t.Errorf("%s: response = %+v, want ok = %v", req.Cmd, resp, wantOK)
	}
	return string(resp.Result)
}

// startRun starts the daemon against a fake IRC server and waits until it is
// on the channel. The daemon is stopped, and its shutdown checked, when the
// test ends.
func startRun(t *testing.T) (conn *irctest.Conn, socket string) {
	t.Helper()
	srv := irctest.NewServer(t)
	path := configPath(t)
	socket = filepath.Join(filepath.Dir(path), "c.sock")
	writeConfig(t, path, srv.Port(), backend)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, path) }()
	t.Cleanup(func() {
		cancel()
		checkStopped(t, done, socket)
	})

	conn = srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	conn.ConfirmInvisible("testbot")
	conn.Expect("JOIN #chan")
	conn.Send(":testbot!~irc@h.example.test JOIN #chan")
	irctest.WaitFor(t, func() bool {
		return strings.Contains(call(t, socket, control.Request{Cmd: "status"}, true), `"joined":true`)
	})
	return conn, socket
}

// checkStopped waits for run to return and verifies that it cleaned up.
func checkStopped(t *testing.T, done <-chan error, socket string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(irctest.Timeout):
		t.Error("run did not stop")
		return
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("control socket left behind: %v", err)
	}
}

// TestRun runs the whole daemon and controls it through its socket.
func TestRun(t *testing.T) {
	conn, socket := startRun(t)

	call(t, socket, control.Request{Cmd: "say", Text: "moi kaikille"}, true)
	conn.Expect("PRIVMSG #chan :moi kaikille")
	if prompt := call(t, socket, control.Request{Cmd: "prompt"}, true); strings.Contains(prompt, "testbot") {
		t.Errorf("the prompt contains the nick: %s", prompt)
	}

	on := true
	call(t, socket, control.Request{Cmd: "listen_only", Value: &on}, true)
	call(t, socket, control.Request{Cmd: "say", Text: "hiljaa"}, false)
	conn.ExpectNothing(100 * time.Millisecond)
}

func TestRunWithoutControlSocket(t *testing.T) {
	srv := irctest.NewServer(t)
	path := configPath(t)
	writeConfig(t, path, srv.Port(), "enabled = false\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, path) }()

	// The socket would be created before the bot connects.
	conn := srv.Accept()
	conn.Expect("USER")
	socket := filepath.Join(filepath.Dir(path), "c.sock")
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("control socket created although it is disabled: %v", err)
	}
	cancel()
	conn.Expect("QUIT")
	conn.Raw.Close()
	checkStopped(t, done, socket)
}

func TestRunStartupErrors(t *testing.T) {
	path := configPath(t)
	if err := run(context.Background(), path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing config: run = %v", err)
	}

	writeConfig(t, path, 1, "")
	// A regular file where the control socket should be.
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "c.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), path); err == nil || !strings.Contains(err.Error(), "control socket") {
		t.Errorf("blocked socket: run = %v", err)
	}
}

// reloadedApp returns an app started with one config and reloaded with
// another: a new model, chat on, a persona and a new server port.
func reloadedApp(t *testing.T) (*app, *syncBuffer) {
	t.Helper()
	path := configPath(t)
	writeConfig(t, path, 1, backend)
	a, logs := newTestApp(t, path)
	writeConfig(t, path, 2, strings.Replace(backend, "m1", "m2", 1)+"[chat]\nenabled = true\npersona = \"Olet merirosvo.\"\n")
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, logs
}

// checkReloaded verifies that a has the chat settings of reloadedApp.
func checkReloaded(t *testing.T, a *app) {
	t.Helper()
	if st := a.Status().Chat; !st.Enabled || st.Model != "fake/m2" {
		t.Errorf("chat status = %+v", st)
	}
	if !strings.Contains(a.SystemPrompt(), "Olet merirosvo.") {
		t.Error("the prompt lacks the new persona")
	}
}

func TestReload(t *testing.T) {
	a, logs := reloadedApp(t)
	checkReloaded(t, a)
	// Only the changed section is reported as needing a restart.
	if out := logs.String(); !strings.Contains(out, "section=server") || strings.Count(out, "section=") != 1 {
		t.Errorf("log = %s", out)
	}
}

func TestReloadKeepsSettingsOnError(t *testing.T) {
	a, _ := reloadedApp(t)
	writeConfig(t, a.path, 0, "") // port 0 is invalid
	if err := a.Reload(context.Background()); err == nil {
		t.Error("reloaded an invalid config")
	}
	checkReloaded(t, a)
}

func TestSetChatEnabledNeedsBackend(t *testing.T) {
	path := configPath(t)
	writeConfig(t, path, 1, "")
	a, _ := newTestApp(t, path)
	ctx := context.Background()
	if err := a.SetChatEnabled(ctx, true); err == nil || a.Status().Chat.Enabled {
		t.Errorf("enabled chat without a backend: err = %v", err)
	}

	writeConfig(t, path, 1, backend)
	if err := a.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		if err := a.SetChatEnabled(ctx, on); err != nil || a.Status().Chat.Enabled != on {
			t.Errorf("SetChatEnabled(%v): err = %v, enabled = %v", on, err, a.Status().Chat.Enabled)
		}
	}
}

func TestReloadOnSIGHUP(t *testing.T) {
	// Keeps SIGHUP from ending the test process if it arrives before
	// reloadOnSIGHUP has registered for it or after it has returned. There is
	// no signal.Stop on purpose: the last signal can arrive after this test.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP)

	path := configPath(t)
	writeConfig(t, path, 1, backend)
	a, _ := newTestApp(t, path)
	writeConfig(t, path, 1, strings.Replace(backend, "m1", "m2", 1))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.reloadOnSIGHUP(ctx) }()
	// Sent repeatedly: a signal sent before reloadOnSIGHUP has registered is
	// lost to it, and there is no way to see when it has. Extra reloads are
	// harmless and run one at a time.
	irctest.WaitFor(t, func() bool {
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		return a.Status().Chat.Model == "fake/m2"
	})
	cancel()
	<-done
}

func TestNewLogger(t *testing.T) {
	ctx := context.Background()
	for _, format := range []string{"text", "json"} {
		log := newLogger(config.Log{Level: "warn", Format: format})
		if log.Enabled(ctx, slog.LevelInfo) || !log.Enabled(ctx, slog.LevelWarn) {
			t.Errorf("%s: wrong level", format)
		}
		if _, isJSON := log.Handler().(*slog.JSONHandler); isJSON != (format == "json") {
			t.Errorf("%s: handler is %T", format, log.Handler())
		}
	}
}
