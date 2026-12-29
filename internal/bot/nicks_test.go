package bot

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"ircbot/internal/irctest"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func checkTexts(t *testing.T, events []Event, want ...string) {
	t.Helper()
	for i, w := range want {
		if events[i].Text != w {
			t.Errorf("event %d = %q, want %q", i, events[i].Text, w)
		}
	}
}

// Until NAMES has listed the members, a message could contain a nick that
// isn't known yet, so it is ignored. Anonymous channels list no members.
func TestMessagesBeforeNamesIgnored(t *testing.T) {
	srv := irctest.NewServer(t)
	_, rec := startBot(t, testConfig(srv.Port()))
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("kahvibot")
	conn.ConfirmInvisible("kahvibot")
	conn.Expect("JOIN")
	conn.Send(
		":kahvibot!~t@h.test JOIN !ABCDEkahvi",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :Pekka ja liisa_ täällä",
		":anonymous!anonymous@h.test PRIVMSG !ABCDEkahvi :liisa_ on täällä", // an ordinary user
		":anonymous!anonymous@anonymous. PRIVMSG !ABCDEkahvi :nimetön viesti",
		":irc.test 353 kahvibot = !ABCDEkahvi :kahvibot @Pekka +liisa_",
		":irc.test 366 kahvibot !ABCDEkahvi :End of NAMES list",
		":Pekka!p@h PRIVMSG !ABCDEkahvi :Pekka ja liisa_ taas",
	)
	checkTexts(t, rec.waitKind(t, EventMessage, 2), "nimetön viesti", "ja taas")
}

// Nicks of people who are no longer, or never were, on the channel are
// removed too, also when the channel is anonymous.
func TestNonMembersRedacted(t *testing.T) {
	_, conn, rec := setup(t, nil)
	conn.Send(
		":Ulkoinen!u@h PRIVMSG !ABCDEkahvi :Ulkoinen moikkaa",
		":liisa_!l@h NICK Liisa2",
		":Pekka!p@h PART !ABCDEkahvi",
		":Liisa2!l@h QUIT :bye",
		":anonymous!anonymous@anonymous. PRIVMSG !ABCDEkahvi :Pekka ja liisa_ ja Liisa2 ja ulkoinen lähtivät",
		":anonymous!anonymous@anonymous. PRIVMSG !ABCDEkahvi :kanava on anonymous",
	)
	checkTexts(t, rec.waitKind(t, EventMessage, 3),
		"moikkaa", "ja ja ja lähtivät", "kanava on anonymous")
}

func TestRecentNicksAreBounded(t *testing.T) {
	b := New(testConfig(1), slog.New(slog.DiscardHandler))
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }
	for i := range maxRecentNicks + 1 {
		now = now.Add(time.Second)
		b.remember(fmt.Sprintf("nick%d", i))
	}
	nicks := strings.Join(b.knownNicks(), " ") + " "
	if len(b.recent) != maxRecentNicks || strings.Contains(nicks, "nick0 ") {
		t.Errorf("%d nicks remembered; want the oldest forgotten", len(b.recent))
	}
	now = now.Add(recentNickAge + time.Second)
	if got := b.knownNicks(); len(got) != 0 {
		t.Errorf("%d nicks known after they expired", len(got))
	}
}

func TestChannelKeyIsNotLogged(t *testing.T) {
	srv := irctest.NewServer(t)
	logs := &syncBuffer{}
	cfg := testConfig(srv.Port())
	b, rec := startBotWithLog(t, cfg, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	conn := connect(t, srv, b, rec) // checks that the server gets the key
	conn.Send(":op!o@h MODE !ABCDEkahvi +k avain", ":irc.test NOTICE * :done")
	irctest.WaitFor(t, func() bool { return strings.Contains(logs.String(), "NOTICE * :done") })
	got := logs.String()
	if strings.Contains(got, "avain") {
		t.Errorf("channel key in the log:\n%s", got)
	}
	if !strings.Contains(got, "JOIN !ABCDEkahvi <redacted>") {
		t.Errorf("log lacks the redacted JOIN:\n%s", got)
	}
}
