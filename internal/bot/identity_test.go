package bot

import (
	"errors"
	"log/slog"
	"os"
	"os/user"
	"slices"
	"strings"
	"testing"

	"ircbot/internal/config"
	"ircbot/internal/privacy"
)

// systemTerms returns the machine's host name and the login name, without
// those the privacy filter ignores as too short or blocks for another reason
// (such as a login name equal to the test config's nick).
func systemTerms(t *testing.T) []string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Skip("no host name:", err)
	}
	u, err := user.Current()
	if err != nil {
		t.Skip("no current user:", err)
	}
	cfg := testConfig(1)
	others := privacy.NewScrubber(cfg.Privacy.MemberNickPolicy, cfg.Privacy.MinNickLength)
	others.SetIdentity("config", append(cfg.Privacy.ExtraTerms, cfg.Identity.Nick, cfg.Server.Host)...)
	return slices.DeleteFunc([]string{host, u.Username}, func(s string) bool {
		return len(s) < privacy.MinTermLen || others.Clean(s, nil).Dropped
	})
}

// The machine's host name and the login name are blocked when
// protect_system_identity is on, and only then.
func TestSystemIdentityIsProtected(t *testing.T) {
	terms := systemTerms(t)
	// The bot isn't connected, so text that passes the filter fails with
	// ErrNotJoined.
	for protect, want := range map[bool]error{true: ErrFiltered, false: ErrNotJoined} {
		cfg := testConfig(1)
		cfg.Privacy.ProtectSystemIdentity = protect
		b := New(cfg, slog.New(slog.DiscardHandler))
		for i, term := range terms {
			// Failures give the index, to keep the name out of CI logs.
			if _, err := b.Say(term); !errors.Is(err, want) {
				t.Errorf("protect=%v: term %d: Say = %v, want %v", protect, i, err, want)
			}
		}
		// Too short to contain a protected term, whatever the machine's name.
		if _, err := b.Say("no"); !errors.Is(err, ErrNotJoined) {
			t.Errorf("protect=%v: ordinary text: Say = %v, want ErrNotJoined", protect, err)
		}
	}
}

// If a server or services change the bot's nick, the new nick is protected
// both ways as well.
func TestForcedNickChangeIsProtected(t *testing.T) {
	b, conn, rec := setup(t, nil)
	conn.Send(
		":kahvibot!~tbuser@h NICK Guest4821",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :guest4821: mitä kuuluu?",
	)
	if msgs := rec.waitKind(t, EventMessage, 1); msgs[0].Text != "mitä kuuluu?" {
		t.Errorf("message = %q, want the new nick removed", msgs[0].Text)
	}
	if _, err := b.Say("olen Guest4821"); !errors.Is(err, ErrFiltered) {
		t.Errorf("Say(new nick) = %v, want ErrFiltered", err)
	}
	if _, err := b.Say("hyvää kuuluu"); err != nil {
		t.Errorf("ordinary text: Say = %v", err)
	}
}

func TestSayRedactsMemberNick(t *testing.T) {
	b, conn, _ := setup(t, func(c *config.Config) { c.Privacy.MemberNickPolicy = privacy.PolicyRedact })
	sent, err := b.Say("Pekka on oikeassa")
	if err != nil {
		t.Fatal(err)
	}
	line := conn.Expect("PRIVMSG")
	for _, text := range []string{sent, line} {
		if strings.Contains(text, "Pekka") || !strings.Contains(text, "on oikeassa") {
			t.Errorf("text = %q, want only the nick removed", text)
		}
	}
}
