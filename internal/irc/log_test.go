package irc

import "testing"

func TestLogLine(t *testing.T) {
	tests := map[string]string{
		"PASS salainen":                         "PASS <redacted>",
		"JOIN #kahvi avain":                     "JOIN #kahvi <redacted>",
		"JOIN #kahvi":                           "JOIN #kahvi",
		":a!b@c JOIN :#kahvi":                   ":a!b@c JOIN :#kahvi",
		":op!o@h MODE #kahvi +k avain":          ":op!o@h MODE #kahvi +k <redacted>",
		":op!o@h MODE #kahvi -k avain":          ":op!o@h MODE #kahvi -k <redacted>",
		":op!o@h MODE #kahvi +ok Pekka avain":   ":op!o@h MODE #kahvi +ok <redacted>",
		":op!o@h MODE #kahvi +o Pekka +k avain": ":op!o@h MODE #kahvi +o Pekka +k <redacted>",
		":op!o@h MODE #kahvi +o kalle":          ":op!o@h MODE #kahvi +o kalle",
		":irc.test 324 me #kahvi +ntk avain":    ":irc.test 324 me #kahvi +ntk <redacted>",
		":irc.test 324 me #kahvi +nt":           ":irc.test 324 me #kahvi +nt",
		"MODE testbot +i":                       "MODE testbot +i",
		"PRIVMSG #kahvi :moi kaikki\r\n":        "PRIVMSG #kahvi :moi kaikki",
	}
	for line, want := range tests {
		m, err := Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		if got := logLine(line, m); got != want {
			t.Errorf("logLine(%q) = %q, want %q", line, got, want)
		}
	}
}
