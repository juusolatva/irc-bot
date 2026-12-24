package irc

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

type parseTest struct {
	name    string
	line    string
	prefix  string
	command string
	params  []string
	tags    map[string]string // checked only if set
}

func TestParse(t *testing.T) {
	tests := []parseTest{
		{
			name:    "ping",
			line:    "PING :irc.example.net\r\n",
			command: "PING",
			params:  []string{"irc.example.net"},
		},
		{
			name:    "privmsg with prefix",
			line:    ":nick!user@host PRIVMSG #chan :hello there",
			prefix:  "nick!user@host",
			command: "PRIVMSG",
			params:  []string{"#chan", "hello there"},
		},
		{
			name:    "anonymous channel message",
			line:    ":anonymous!anonymous@anonymous. PRIVMSG !ABCDEchan :moi",
			prefix:  "anonymous!anonymous@anonymous.",
			command: "PRIVMSG",
			params:  []string{"!ABCDEchan", "moi"},
		},
		{
			name:    "numeric with middle params",
			line:    ":server 005 bot NICKLEN=9 CHANTYPES=#&!+ :are supported",
			prefix:  "server",
			command: "005",
			params:  []string{"bot", "NICKLEN=9", "CHANTYPES=#&!+", "are supported"},
		},
		{
			name:    "lowercase command and extra spaces",
			line:    ":srv   join   #chan",
			prefix:  "srv",
			command: "JOIN",
			params:  []string{"#chan"},
		},
		{
			name:    "empty trailing",
			line:    "TOPIC #chan :",
			command: "TOPIC",
			params:  []string{"#chan", ""},
		},
		{
			name:    "trailing containing colon",
			line:    "PRIVMSG #c :a :b",
			command: "PRIVMSG",
			params:  []string{"#c", "a :b"},
		},
		{
			name:    "tags",
			line:    `@time=2026-01-01T00:00:00Z;x=a\sb\:c :n PRIVMSG #c :hi`,
			prefix:  "n",
			command: "PRIVMSG",
			params:  []string{"#c", "hi"},
			tags:    map[string]string{"time": "2026-01-01T00:00:00Z", "x": "a b;c"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { checkParse(t, tt) })
	}
}

func checkParse(t *testing.T, tt parseTest) {
	t.Helper()
	m, err := Parse(tt.line)
	if err != nil {
		t.Fatalf("Parse(%q) error: %v", tt.line, err)
	}
	if m.Prefix != tt.prefix {
		t.Errorf("prefix = %q, want %q", m.Prefix, tt.prefix)
	}
	if m.Command != tt.command {
		t.Errorf("command = %q, want %q", m.Command, tt.command)
	}
	if !reflect.DeepEqual(m.Params, tt.params) {
		t.Errorf("params = %q, want %q", m.Params, tt.params)
	}
	if tt.tags != nil && !reflect.DeepEqual(m.Tags, tt.tags) {
		t.Errorf("tags = %v, want %v", m.Tags, tt.tags)
	}
}

func TestParseInvalid(t *testing.T) {
	for _, line := range []string{"", "\r\n", ":prefixonly", "@tagsonly", ":prefix "} {
		if _, err := Parse(line); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", line)
		}
	}
}

func TestParseSource(t *testing.T) {
	tests := map[string]Source{
		"nick!user@host.example": {Nick: "nick", User: "user", Host: "host.example"},
		"irc.example.net":        {Nick: "irc.example.net"},
		"nick@host":              {Nick: "nick", Host: "host"},
		"nick":                   {Nick: "nick"},
	}
	for in, want := range tests {
		got := ParseSource(in)
		if got != want {
			t.Errorf("ParseSource(%q) = %+v, want %+v", in, got, want)
		}
		if got.String() != in {
			t.Errorf("String() = %q, want %q", got.String(), in)
		}
	}
	if !ParseSource("irc.example.net").IsServer() {
		t.Error("server source not detected")
	}
	if ParseSource("nick!u@h").IsServer() {
		t.Error("user source detected as server")
	}
}

func TestEncode(t *testing.T) {
	tests := []struct {
		msg  *Message
		want string
	}{
		{NewMessage("privmsg", "#chan", "hello world"), "PRIVMSG #chan :hello world"},
		{NewMessage("JOIN", "#chan"), "JOIN #chan"},
		{NewMessage("JOIN", "#chan", "key"), "JOIN #chan key"},
		{NewMessage("PONG", ":weird"), "PONG ::weird"},
		{NewMessage("QUIT", ""), "QUIT :"},
		{NewMessage("NICK", "bot"), "NICK bot"},
	}
	for _, tt := range tests {
		got, err := tt.msg.Encode()
		if err != nil {
			t.Errorf("Encode(%v) error: %v", tt.msg, err)
			continue
		}
		if got != tt.want {
			t.Errorf("Encode() = %q, want %q", got, tt.want)
		}
	}
}

func TestEncodeRejectsInjection(t *testing.T) {
	bad := []*Message{
		NewMessage("PRIVMSG", "#chan", "hi\r\nQUIT :bye"),
		NewMessage("PRIVMSG", "#chan", "hi\nJOIN #other"),
		NewMessage("PRIVMSG", "#chan", "nul\x00byte"),
		NewMessage("PRIVMSG", "#chan with space", "x"),
		NewMessage("PRIVMSG", ":colon", "x"),
		NewMessage("PRIV MSG", "x"),
		NewMessage(""),
	}
	for _, m := range bad {
		if s, err := m.Encode(); err == nil {
			t.Errorf("Encode(%#v) = %q, want error", m, s)
		}
	}
}

func TestEncodeRejectsBadPrefix(t *testing.T) {
	m := &Message{Prefix: "a b", Command: "PING"}
	if _, err := m.Encode(); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("err = %v, want ErrInvalidMessage", err)
	}
}

func TestEncodeTooLong(t *testing.T) {
	_, err := NewMessage("PRIVMSG", "#chan", strings.Repeat("a", 600)).Encode()
	if !errors.Is(err, ErrLineTooLong) {
		t.Errorf("err = %v, want ErrLineTooLong", err)
	}
}

func TestRoundTrip(t *testing.T) {
	lines := []string{
		":n!u@h PRIVMSG #c :hello there",
		"PING x",
		":s 001 bot :Welcome to the network",
	}
	for _, line := range lines {
		m, err := Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		got, err := m.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if got != line {
			t.Errorf("round trip %q -> %q", line, got)
		}
	}
}

func TestParseTagValues(t *testing.T) {
	m, err := Parse(`@a=x\:y\sz\\;;b=1\r\n\q;c PING`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": `x;y z\`, "b": "1\r\nq", "c": ""}
	if !reflect.DeepEqual(m.Tags, want) {
		t.Errorf("tags = %q, want %q", m.Tags, want)
	}
}

func TestMessageAccessors(t *testing.T) {
	m := &Message{Prefix: "Pekka!p@h.example.test", Command: "KICK", Params: []string{"#chan", "joku"}}
	if src := m.Source(); src.Nick != "Pekka" || src.User != "p" || src.Host != "h.example.test" {
		t.Errorf("source = %+v", src)
	}
	if m.Param(1) != "joku" || m.Param(2) != "" || m.Param(-1) != "" {
		t.Errorf("params = %q, %q, %q", m.Param(1), m.Param(2), m.Param(-1))
	}
	if m.Trailing() != "joku" || (&Message{Command: "PING"}).Trailing() != "" {
		t.Error("wrong trailing parameter")
	}
}
