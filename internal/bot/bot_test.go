package bot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/user"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ircbot/internal/config"
	"ircbot/internal/irctest"
	"ircbot/internal/privacy"
)

type eventRecorder struct {
	mu     sync.Mutex
	events []Event
}

func (r *eventRecorder) HandleEvent(_ context.Context, ev Event, _ Responder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *eventRecorder) snapshot() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func (r *eventRecorder) waitKind(t *testing.T, kind EventKind, n int) []Event {
	t.Helper()
	var got []Event
	irctest.WaitFor(t, func() bool {
		got = got[:0]
		for _, ev := range r.snapshot() {
			if ev.Kind == kind {
				got = append(got, ev)
			}
		}
		return len(got) >= n
	})
	return got
}

func testConfig(port int) *config.Config {
	cfg := config.Default()
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = port
	cfg.Server.TLS = false
	cfg.Server.ReconnectMin = 50 * time.Millisecond
	cfg.Server.ReconnectMax = 100 * time.Millisecond
	cfg.Identity.Nick = "kahvibot"
	cfg.Channel.Name = "!ABCDEkahvi"
	cfg.Channel.Key = "avain"
	cfg.Channel.RejoinDelay = 50 * time.Millisecond
	cfg.Flood.Interval = time.Millisecond
	cfg.Bot.ListenOnly = false
	cfg.Privacy.ProtectSystemIdentity = false
	cfg.Privacy.ExtraTerms = []string{"Meikäläinen"}
	return &cfg
}

// startBot runs a bot against a fake server. Use connect to complete
// registration and the channel join.
func startBot(t *testing.T, cfg *config.Config) (*Bot, *eventRecorder) {
	t.Helper()
	rec := &eventRecorder{}
	b := New(cfg, slog.New(slog.DiscardHandler), rec)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = b.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("bot did not stop")
		}
	})
	return b, rec
}

func connect(t *testing.T, srv *irctest.Server, b *Bot, rec *eventRecorder) *irctest.Conn {
	t.Helper()
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	if got := conn.Expect("JOIN"); got != "JOIN !ABCDEkahvi avain" {
		t.Fatalf("join line = %q", got)
	}
	conn.Send(
		":kahvibot!~tbuser@dsl-10-1-2-3.example-isp.test JOIN !ABCDEkahvi",
		":irc.test 353 kahvibot = !ABCDEkahvi :kahvibot @Pekka +liisa_",
		":irc.test 366 kahvibot !ABCDEkahvi :End of NAMES list",
	)
	rec.waitKind(t, EventJoined, 1)
	irctest.WaitFor(t, func() bool { return len(b.MemberNicks()) == 2 })
	return conn
}

func setup(t *testing.T, mutate func(*config.Config)) (*Bot, *irctest.Conn, *eventRecorder) {
	t.Helper()
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	if mutate != nil {
		mutate(cfg)
	}
	b, rec := startBot(t, cfg)
	return b, connect(t, srv, b, rec), rec
}

func TestJoinAndMembers(t *testing.T) {
	b, conn, _ := setup(t, nil)
	if got := b.MemberNicks(); !reflect.DeepEqual(got, []string{"Pekka", "liisa_"}) {
		t.Errorf("members = %q", got)
	}

	conn.Send(
		":Matti!m@h JOIN !ABCDEkahvi",
		":Pekka!p@h NICK Pekka2",
		":liisa_!l@h PART !ABCDEkahvi :bye",
		":anonymous!anonymous@anonymous. JOIN !ABCDEkahvi",
	)
	want := []string{"Matti", "Pekka2"}
	irctest.WaitFor(t, func() bool { return reflect.DeepEqual(b.MemberNicks(), want) })

	conn.Send(":Matti!m@h QUIT :gone")
	irctest.WaitFor(t, func() bool { return reflect.DeepEqual(b.MemberNicks(), []string{"Pekka2"}) })

	st := b.Status()
	if !st.Connected || !st.Joined || st.Channel != "!ABCDEkahvi" {
		t.Errorf("status = %+v", st)
	}
}

func TestEventsHaveNoSenderAndIgnoreCTCP(t *testing.T) {
	b, conn, rec := setup(t, nil)

	conn.Send(
		":anonymous!anonymous@anonymous. PRIVMSG !ABCDEkahvi :moi kaikille",
		":anonymous!anonymous@anonymous. PRIVMSG !abcdekahvi :\x01ACTION keittää kahvia\x01",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :\x01VERSION\x01",
		":Pekka!p@h PRIVMSG kahvibot :\x01VERSION\x01",
		":Pekka!p@h PRIVMSG kahvibot :mikä kanava tämä on?",
		":Pekka!p@h NOTICE kahvibot :hei",
		":Pekka!p@h PRIVMSG #other :ei meille",
	)

	msgs := rec.waitKind(t, EventMessage, 1)
	acts := rec.waitKind(t, EventAction, 1)
	if msgs[0].Text != "moi kaikille" {
		t.Errorf("message text = %q", msgs[0].Text)
	}
	if acts[0].Text != "keittää kahvia" {
		t.Errorf("action text = %q", acts[0].Text)
	}

	// Nothing is sent back: no CTCP replies, no private-message replies.
	conn.ExpectNothing(200 * time.Millisecond)

	time.Sleep(50 * time.Millisecond)
	if n := len(rec.waitKind(t, EventMessage, 1)); n != 1 {
		t.Errorf("got %d message events, want 1 (others must be ignored)", n)
	}
	if !b.Status().Anonymous {
		t.Error("anonymous channel not detected")
	}
}

func TestSay(t *testing.T) {
	b, conn, rec := setup(t, nil)

	sent, err := b.Say("  hyvää\nhuomenta  ")
	if err != nil {
		t.Fatal(err)
	}
	if sent != "hyvää huomenta" {
		t.Errorf("sent = %q", sent)
	}
	conn.Expect("PRIVMSG !ABCDEkahvi :hyvää huomenta")
	if own := rec.waitKind(t, EventOwn, 1); own[0].Text != "hyvää huomenta" {
		t.Errorf("own event text = %q", own[0].Text)
	}
}

func TestSayPrivacyFilter(t *testing.T) {
	b, conn, _ := setup(t, nil)

	blocked := map[string]string{
		"own nick":          "minä olen KahviBot",
		"username from 001": "käyttäjäni on tbuser",
		"host from 001":     "olen dsl-10-1-2-3.example-isp.test",
		"server name":       "palvelin on irc.test",
		"ip address":        "yhteys 192.0.2.44",
		"member nick":       "pekka on oikeassa",
		"extra term":        "Meikäläinen tässä",
		"configured host":   "127.0.0.1 on localhost",
	}
	for name, text := range blocked {
		if _, err := b.Say(text); !errors.Is(err, ErrFiltered) {
			t.Errorf("%s: Say(%q) err = %v, want ErrFiltered", name, text, err)
		}
	}
	conn.ExpectNothing(200 * time.Millisecond)
	if b.Status().Filtered != int64(len(blocked)) {
		t.Errorf("filtered count = %d", b.Status().Filtered)
	}
}

func TestSayListenOnly(t *testing.T) {
	b, conn, rec := setup(t, func(c *config.Config) { c.Bot.ListenOnly = true })

	sent, err := b.Say("tämä jää sanomatta")
	if !errors.Is(err, ErrListenOnly) || sent != "tämä jää sanomatta" {
		t.Errorf("Say = %q, %v; want text and ErrListenOnly", sent, err)
	}
	conn.ExpectNothing(200 * time.Millisecond)
	if len(rec.snapshot()) != 1 { // only the join event
		t.Errorf("unexpected events: %+v", rec.snapshot())
	}

	b.SetListenOnly(false)
	if _, err := b.Say("nyt puhun"); err != nil {
		t.Fatal(err)
	}
	conn.Expect("PRIVMSG !ABCDEkahvi :nyt puhun")
}

func TestSayMaxLines(t *testing.T) {
	b, conn, _ := setup(t, func(c *config.Config) { c.Bot.MaxLines = 2 })

	long := ""
	for i := 0; i < 300; i++ {
		long += "sana "
	}
	sent, err := b.Say(long)
	if err != nil {
		t.Fatal(err)
	}
	first := conn.Expect("PRIVMSG")
	second := conn.Expect("PRIVMSG")
	conn.ExpectNothing(200 * time.Millisecond)
	for _, l := range []string{first, second} {
		if len(l)+2+prefixReserve > 512 {
			t.Errorf("line too long once relayed: %d bytes", len(l))
		}
	}
	if len(sent) >= len(long)-1 {
		t.Error("reply was not truncated")
	}
}

func TestKickRejoin(t *testing.T) {
	b, conn, rec := setup(t, nil)

	conn.Send(":Pekka!p@h KICK !ABCDEkahvi kahvibot :pois")
	rec.waitKind(t, EventLeft, 1)
	if b.Status().Joined {
		t.Error("still marked joined after kick")
	}
	if _, err := b.Say("hei"); !errors.Is(err, ErrNotJoined) {
		t.Errorf("Say after kick err = %v, want ErrNotJoined", err)
	}
	conn.Expect("JOIN !ABCDEkahvi avain")
}

func TestNoRejoinAfterShutdown(t *testing.T) {
	srv := irctest.NewServer(t)
	b := New(testConfig(srv.Port()), slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = b.Run(ctx)

	b.scheduleRejoin()
	b.mu.Lock()
	timer := b.rejoinTimer
	b.mu.Unlock()
	if timer != nil {
		t.Error("rejoin scheduled after shutdown")
	}
}

func TestJoinWaitsForInvisible(t *testing.T) {
	srv := irctest.NewServer(t)
	startBot(t, testConfig(srv.Port()))
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ExpectExact("MODE kahvibot +i")
	conn.ExpectExact("MODE kahvibot")
	conn.ExpectNothing(200 * time.Millisecond)

	// The server confirms by echoing the change.
	conn.Send(":kahvibot MODE kahvibot :+i")
	conn.Expect("JOIN !ABCDEkahvi avain")
}

func TestNoJoinWithoutInvisible(t *testing.T) {
	srv := irctest.NewServer(t)
	startBot(t, testConfig(srv.Port()))
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ExpectExact("MODE kahvibot +i")
	conn.ExpectExact("MODE kahvibot")

	// The server ignored +i: no echo, and the query shows only +w. Another
	// user's mode change must not count either.
	conn.Send(
		":irc.test MODE Pekka :+i",
		":irc.test 221 kahvibot +w",
	)
	conn.ExpectNothing(300 * time.Millisecond)
}

func TestRejoinWaitsForInvisible(t *testing.T) {
	b, conn, rec := setup(t, nil)

	// An operator removes +i; the client sets it again.
	conn.Send(":oper!o@h MODE kahvibot :-i")
	conn.ExpectExact("MODE kahvibot +i")
	conn.Send(":Pekka!p@h KICK !ABCDEkahvi kahvibot :pois")
	rec.waitKind(t, EventLeft, 1)

	// The rejoin delay passes, but +i is not confirmed yet.
	conn.ExpectNothing(300 * time.Millisecond)
	if b.Status().Joined {
		t.Error("marked joined after kick")
	}

	conn.Send(":kahvibot MODE kahvibot :+i")
	conn.Expect("JOIN !ABCDEkahvi avain")
}

func TestCannotJoinRetries(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	startBot(t, cfg)
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	conn.Expect("JOIN !ABCDEkahvi")
	conn.Send(":irc.test 474 kahvibot !ABCDEkahvi :Cannot join channel (+b)")
	conn.Expect("JOIN !ABCDEkahvi")
}

func TestReconnectRejoins(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	b, rec := startBot(t, cfg)
	conn := connect(t, srv, b, rec)

	conn.Raw.Close()
	rec.waitKind(t, EventLeft, 1)
	if len(b.MemberNicks()) != 0 {
		t.Error("members not cleared on disconnect")
	}
	connect(t, srv, b, rec)
	rec.waitKind(t, EventJoined, 2)
}

func TestIncomingTextHasNoNicks(t *testing.T) {
	_, conn, rec := setup(t, nil)
	conn.Send(
		":Pekka!p@h PRIVMSG !ABCDEkahvi :kahvibot: oletko botti?",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :liisa_ ja KahviBot juttelee",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :kahvibot",
	)
	rec.waitKind(t, EventMessage, 2)
	// Give a third message time to arrive if it was wrongly let through.
	time.Sleep(50 * time.Millisecond)
	msgs := rec.waitKind(t, EventMessage, 2)
	if len(msgs) != 2 {
		t.Fatalf("got %d events, want 2 (a message that is only a nick is dropped)", len(msgs))
	}
	if msgs[0].Text != "oletko botti?" || msgs[1].Text != "ja juttelee" {
		t.Errorf("texts = %q, %q", msgs[0].Text, msgs[1].Text)
	}
}

func TestMatchesConfiguredChannel(t *testing.T) {
	tests := []struct {
		name, configured string
		want             bool
	}{
		{"!ABCDEkahvi", "!ABCDEkahvi", true},
		{"!abcdekahvi", "!ABCDEkahvi", true},
		{"!ABCDEkahvi", "!kahvi", true},
		{"!XYZ12KAHVI", "!!kahvi", true},
		{"#kahvi", "#kahvi", true},
		{"!ABCDEkahvila", "!kahvi", false},
		{"!ABCDkahvi", "!kahvi", false},
		{"!kahvi", "!!kahvi", false},
		{"#ABCDEkahvi", "#kahvi", false},
		{"!ABCDEkahvi", "#kahvi", false},
		{"!ABCDE", "!kahvi", false},
	}
	for _, tt := range tests {
		if got := matchesConfigured(tt.name, tt.configured); got != tt.want {
			t.Errorf("matchesConfigured(%q, %q) = %v, want %v", tt.name, tt.configured, got, tt.want)
		}
	}
}

// joinAs completes registration and answers the bot's JOIN with the
// channel's full name.
func joinAs(t *testing.T, conn *irctest.Conn, rec *eventRecorder, wantJoin, full string, joins int) {
	t.Helper()
	if got := conn.Expect("JOIN"); got != wantJoin {
		t.Fatalf("join line = %q, want %q", got, wantJoin)
	}
	conn.Send(
		":kahvibot!~tbuser@dsl-10-1-2-3.example-isp.test JOIN "+full,
		":irc.test 353 kahvibot = "+full+" :kahvibot @Pekka",
		":irc.test 366 kahvibot "+full+" :End of NAMES list",
	)
	rec.waitKind(t, EventJoined, joins)
}

func TestShortChannelName(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	cfg.Channel.Name = "!kahvi"
	b, rec := startBot(t, cfg)
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	joinAs(t, conn, rec, "JOIN !kahvi avain", "!ABCDEkahvi", 1)

	irctest.WaitFor(t, func() bool { return len(b.MemberNicks()) == 1 })
	if st := b.Status(); st.Channel != "!ABCDEkahvi" {
		t.Errorf("status channel = %q", st.Channel)
	}
	conn.Send(":anonymous!anonymous@anonymous. PRIVMSG !ABCDEkahvi :moi")
	if msgs := rec.waitKind(t, EventMessage, 1); msgs[0].Text != "moi" {
		t.Errorf("message = %q", msgs[0].Text)
	}
	if _, err := b.Say("no moi"); err != nil {
		t.Fatal(err)
	}
	conn.Expect("PRIVMSG !ABCDEkahvi :no moi")

	// Rejoining after a kick uses the full name.
	conn.Send(":Pekka!p@h KICK !ABCDEkahvi kahvibot :pois")
	conn.Expect("JOIN !ABCDEkahvi avain")
}

func TestCreatedChannelIsNotCreatedAgain(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	cfg.Channel.Name = "!!kahvi"
	cfg.Channel.Key = ""
	_, rec := startBot(t, cfg)
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	joinAs(t, conn, rec, "JOIN !!kahvi", "!XYZ12kahvi", 1)

	// After a reconnect, rejoin the channel that was created, not a new one.
	conn.Raw.Close()
	conn = srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	if got := conn.Expect("JOIN"); got != "JOIN !XYZ12kahvi" {
		t.Fatalf("rejoin line = %q", got)
	}

	// The channel is gone: fall back to the configured name.
	conn.Send(":irc.test 403 kahvibot !XYZ12kahvi :No such channel")
	joinAs(t, conn, rec, "JOIN !!kahvi", "!QRS34kahvi", 2)
}

func TestOtherBangChannelIsNotOurs(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	cfg.Channel.Name = "!kahvi"
	_, rec := startBot(t, cfg)
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	joinAs(t, conn, rec, "JOIN !kahvi avain", "!ABCDEkahvi", 1)

	// Once the full name is known, a channel with the same short name but
	// another ID is not ours.
	conn.Send(":anonymous!anonymous@anonymous. PRIVMSG !VWXYZkahvi :väärä kanava")
	conn.Send(":anonymous!anonymous@anonymous. PRIVMSG !ABCDEkahvi :oikea kanava")
	msgs := rec.waitKind(t, EventMessage, 1)
	if len(msgs) != 1 || msgs[0].Text != "oikea kanava" {
		t.Errorf("messages = %+v", msgs)
	}
}

// systemTerms returns the machine's host name and the login name, without
// those too short for the privacy filter.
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
	return slices.DeleteFunc([]string{host, u.Username}, func(s string) bool { return len(s) < privacy.MinTermLen })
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
			if _, err := b.Say("koneeni on " + term); !errors.Is(err, want) {
				t.Errorf("protect=%v: term %d: Say = %v, want %v", protect, i, err, want)
			}
		}
		if _, err := b.Say("kahvi on valmista"); !errors.Is(err, ErrNotJoined) {
			t.Errorf("protect=%v: ordinary text: Say = %v, want ErrNotJoined", protect, err)
		}
	}
}

// If a server or services change the bot's nick, the new one is protected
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

func TestOtherChannelsDontAffectState(t *testing.T) {
	b, conn, rec := setup(t, nil)
	conn.Send(
		":Matti!m@h JOIN #other",
		":irc.test 353 kahvibot = #other :Matti Teppo",
		":kahvibot!~tbuser@h PART #other",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :moi",
	)
	rec.waitKind(t, EventMessage, 1)
	if got := b.MemberNicks(); !reflect.DeepEqual(got, []string{"Pekka", "liisa_"}) {
		t.Errorf("members = %q", got)
	}
	if !b.Status().Joined {
		t.Error("parting another channel marked the bot as not joined")
	}
}

func TestForcedPart(t *testing.T) {
	b, conn, rec := setup(t, nil)
	conn.Send(":kahvibot!~tbuser@h PART !ABCDEkahvi")
	rec.waitKind(t, EventLeft, 1)
	if st := b.Status(); st.Joined || st.Members != 0 {
		t.Errorf("status after part = %+v", st)
	}
	// Unlike after a kick, the bot stays out.
	conn.ExpectNothing(200 * time.Millisecond)
}

func TestFullEventQueueDropsEvents(t *testing.T) {
	b := New(testConfig(1), slog.New(slog.DiscardHandler)) // not running: nothing reads events
	for range eventQueueSize + 2 {
		b.emit(EventMessage, "moi")
	}
	if got := b.Status().DroppedEvents; got != 2 {
		t.Errorf("dropped = %d, want 2", got)
	}
}

func TestLogHandler(t *testing.T) {
	for kind, want := range map[EventKind]string{
		EventMessage:  "kind=message text=moi",
		EventAction:   "kind=action text=moi",
		EventOwn:      "kind=own text=moi",
		EventJoined:   "kind=joined\n",
		EventLeft:     "kind=left\n",
		EventKind(99): "kind=unknown\n",
	} {
		var logs bytes.Buffer
		LogHandler{Log: slog.New(slog.NewTextHandler(&logs, nil))}.HandleEvent(
			context.Background(), Event{Kind: kind, Text: "moi"}, nil)
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log = %q, want %q", logs.String(), want)
		}
	}
}
