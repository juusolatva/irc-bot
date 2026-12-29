package main

import (
	"strings"
	"testing"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/control"
)

func TestEscapeControls(t *testing.T) {
	tests := map[string]string{
		"\x1b[2Jmoi\x07":        `\x1b[2Jmoi\x07`,
		"a\rb\x7f\u009b1m":      `a\x0db\x7f\x9b1m`,
		"\u202eabc":             `\u202eabc`,
		"hyvää\n\tpäivää 👍 [1]": "hyvää\n\tpäivää 👍 [1]",
	}
	for in, want := range tests {
		if got := escapeControls(in); got != want {
			t.Errorf("escapeControls(%q) = %q, want %q", in, got, want)
		}
	}
}

// Text from the LLM backend and the IRC server can't control the terminal
// or imitate other status rows.
func TestStatusIsSafeForTerminal(t *testing.T) {
	path := startServer(t, &fakeBot{status: control.Status{
		Bot:  bot.Status{Connected: true, Server: "irc\x1b]0;x\x07.test"},
		Chat: &chat.Status{LastError: "HTTP 500: \x1b[2Jx\r\nfake: ok", LastErrorAt: time.Now()},
	}})
	got := runCtl("-socket", path, "status")
	if got.code != 0 {
		t.Errorf("exit code %d", got.code)
	}
	for _, bad := range []string{"\x1b", "\x07", "\r", "\nfake"} {
		if strings.Contains(got.stdout, bad) {
			t.Errorf("output contains %q: %q", bad, got.stdout)
		}
	}
	if !strings.Contains(got.stdout, `HTTP 500: \x1b[2Jx; fake: ok`) {
		t.Errorf("error text missing: %q", got.stdout)
	}
}
