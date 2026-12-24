package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/control"
)

// fakeBot answers control requests with fixed data.
type fakeBot struct{ status control.Status }

func (f *fakeBot) Status() control.Status                     { return f.status }
func (f *fakeBot) Say(text string) (string, error)            { return text, nil }
func (f *fakeBot) SetListenOnly(bool)                         {}
func (f *fakeBot) SetChatEnabled(context.Context, bool) error { return nil }
func (f *fakeBot) Reload(context.Context) error               { return errors.New("bad config") }
func (f *fakeBot) SystemPrompt() string                       { return "Olet merirosvo." }

// startServer serves fb on a control socket and returns the socket's path.
func startServer(t *testing.T, fb *fakeBot) string {
	t.Helper()
	// Unix socket paths are limited to ~108 bytes, so keep this short.
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "c.sock")
	srv := control.NewServer(path, fb, slog.New(slog.DiscardHandler))
	ln, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return path
}

// result is the outcome of one ircbotctl command.
type result struct {
	code           int
	stdout, stderr string
}

func runCtl(args ...string) result {
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// checkStderr verifies that a command ends with the given exit code, prints
// nothing to stdout and mentions want on stderr.
func checkStderr(t *testing.T, args []string, code int, want string) {
	t.Helper()
	got := runCtl(args...)
	if got.code != code {
		t.Errorf("%q: exit code %d, want %d", args, got.code, code)
	}
	if got.stdout != "" {
		t.Errorf("%q: unexpected output %q", args, got.stdout)
	}
	if !strings.Contains(got.stderr, want) {
		t.Errorf("%q: stderr = %q, want it to contain %q", args, got.stderr, want)
	}
}

func TestCommands(t *testing.T) {
	path := startServer(t, &fakeBot{})
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"say", "moi", "vaan"}, "sent: moi vaan\n"},
		{[]string{"listen-only", "on"}, "listen-only: on\n"},
		{[]string{"listen-only", "off"}, "listen-only: off\n"},
		{[]string{"chat", "on"}, "chat: on\n"},
		{[]string{"chat", "off"}, "chat: off\n"},
		{[]string{"prompt"}, "Olet merirosvo.\n"},
	} {
		got := runCtl(append([]string{"-socket", path}, tt.args...)...)
		if want := (result{stdout: tt.want}); got != want {
			t.Errorf("%q: got %+v, want %+v", tt.args, got, want)
		}
	}
}

func TestCommandFailureExitsWithOne(t *testing.T) {
	path := startServer(t, &fakeBot{})
	missing := t.TempDir()
	checkStderr(t, []string{"-socket", path, "reload"}, 1, "ircbotctl: bad config\n")
	checkStderr(t, []string{"-socket", filepath.Join(missing, "none.sock"), "status"}, 1, "cannot reach the bot")
	checkStderr(t, []string{"-config", filepath.Join(missing, "none.toml"), "status"}, 1, "none.toml")
}

func TestInvalidUsage(t *testing.T) {
	const usageLine = "Usage: ircbotctl"
	for _, args := range [][]string{
		{},
		{"dance"},
		{"say"},
		{"say", " "},
		{"chat"},
		{"chat", "maybe"},
		{"listen-only"},
		{"listen-only", "on", "off"},
		{"-nonsense"},
	} {
		checkStderr(t, args, 2, usageLine)
	}
	// Asking for help is not an error.
	checkStderr(t, []string{"-h"}, 0, usageLine)
}

func TestSocketPath(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1234")
	cfg := filepath.Join(t.TempDir(), "config.toml")
	content := `
[server]
host = "irc.example.test"
[identity]
nick = "testbot"
[channel]
name = "#chan"
[control]
socket = "/run/from-config.sock"
`
	if err := os.WriteFile(cfg, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ config, socket, want string }{
		{"", "", "/run/user/1234/ircbot/control.sock"},
		{cfg, "", "/run/from-config.sock"},
		{cfg, "/run/flag.sock", "/run/flag.sock"},
	} {
		if got, err := socketPath(tt.config, tt.socket); err != nil || got != tt.want {
			t.Errorf("socketPath(%q, %q) = %q, %v; want %q", tt.config, tt.socket, got, err, tt.want)
		}
	}
}

// statusRows runs the status command and returns its "key: value" rows.
func statusRows(t *testing.T, fb *fakeBot) map[string]string {
	t.Helper()
	got := runCtl("-socket", startServer(t, fb), "status")
	if got.code != 0 {
		t.Fatalf("status: %+v", got)
	}
	rows := make(map[string]string)
	for _, line := range strings.Split(got.stdout, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			rows[k] = strings.TrimSpace(v)
		}
	}
	return rows
}

// checkRows verifies the rows named in want.
func checkRows(t *testing.T, rows, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if rows[k] != v {
			t.Errorf("row %q = %q, want %q", k, rows[k], v)
		}
	}
}

func TestStatusFull(t *testing.T) {
	hourAgo := time.Now().Add(-time.Hour)
	rows := statusRows(t, &fakeBot{control.Status{
		Bot: bot.Status{
			Connected: true, Server: "irc.example.test", Nick: "testbot", Channel: "#chan",
			Joined: true, Members: 3, ListenOnly: true, Sent: 7, Filtered: 2, DroppedEvents: 1,
			Started: hourAgo, LastActivity: hourAgo,
		},
		Chat: &chat.Status{
			Enabled: true, Model: "fake/m", WakeWords: []string{"kahvi", "tee"}, Busy: true,
			RepliesLastHour: 4, MaxPerHour: 20, LastReply: hourAgo,
			LastBackend: "fake", LastLatency: "1.2s", LastError: "timeout", LastErrorAt: hourAgo,
		},
	}})
	checkRows(t, rows, map[string]string{
		"connected": "yes", "server": "irc.example.test", "nick": "testbot", "channel": "#chan",
		"joined": "yes", "anonymous channel": "no", "known members": "3", "listen-only": "on",
		"messages sent": "7", "filtered replies": "2", "dropped events": "1",
		"chat": "on", "model": "fake/m", "wake words": "kahvi, tee", "replies/hour": "4 of max 20",
		"last backend": "fake (1.2s)", "busy": "preparing a reply",
	})
	// Ages depend on the clock, so check only their form.
	for key, suffix := range map[string]string{"last activity": " ago", "last reply": " ago", "last error": "ago: timeout"} {
		if !strings.HasSuffix(rows[key], suffix) {
			t.Errorf("row %q = %q, want it to end with %q", key, rows[key], suffix)
		}
	}
}

func TestStatusLeavesOutUnknownValues(t *testing.T) {
	rows := statusRows(t, &fakeBot{control.Status{Chat: &chat.Status{}}})
	checkRows(t, rows, map[string]string{"connected": "no", "joined": "no", "chat": "off"})
	for _, key := range []string{
		"server", "nick", "dropped events", "last activity",
		"wake words", "last reply", "last backend", "busy", "last error",
	} {
		if v, ok := rows[key]; ok {
			t.Errorf("unexpected row %q = %q", key, v)
		}
	}
}

func TestPrintResultRejectsBadJSON(t *testing.T) {
	for _, cmd := range []string{"status", "say", "listen_only", "chat", "prompt"} {
		var out bytes.Buffer
		if err := printResult(&out, cmd, []byte(`"unexpected"`)); err == nil {
			t.Errorf("%s: no error, printed %q", cmd, out.String())
		}
	}
	var out bytes.Buffer
	if err := printResult(&out, "reload", nil); err != nil || !strings.HasPrefix(out.String(), "reloaded") {
		t.Errorf("reload: printed %q, err = %v", out.String(), err)
	}
}
