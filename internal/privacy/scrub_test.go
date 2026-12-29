package privacy

import "testing"

func TestNormalize(t *testing.T) {
	tests := map[string]string{
		"  moi   kaikki \n\n mitä  kuuluu ": "moi kaikki mitä kuuluu",
		"\x01ACTION waves\x01":              "ACTION waves",
		"\x02bold\x02 \x0304colour\x03":     "bold colour",
		"/quit hah":                         "quit hah",
		"!op me":                            "op me",
		" / ! /join #x":                     "join #x",
		"line1\r\nPRIVMSG #x :injected":     "line1 PRIVMSG #x :injected",
		"zero\u200bwidth":                   "zerowidth",
		"\t\n":                              "",
		"hyvää päivää":                      "hyvää päivää",
	}
	for in, want := range tests {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIdentityTermsDrop(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity("nick", "Kahvi[bot]")
	s.SetIdentity("host", "dsl-42.example-isp.fi")
	s.SetIdentity("realname", "Matti Meikäläinen")
	s.SetIdentity("user", "~kahvi")

	drop := []string{
		"olen kahvi{bot}",                     // rfc1459 case folding
		"KAHVI[BOT]: moi",                     // upper case
		"yhteys dsl-42.EXAMPLE-ISP.fi kautta", // host name, any case
		"nimeni on Matti Meikäläinen",
		"käyttäjä kahvi",
	}
	for _, text := range drop {
		if r := s.Clean(text, nil); !r.Dropped {
			t.Errorf("Clean(%q) = %q, want dropped", text, r.Text)
		}
	}

	keep := []string{
		"kahvila on kiva", // "kahvi" only as part of a longer word
		"tämä on ihan tavallinen viesti",
	}
	for _, text := range keep {
		if r := s.Clean(text, nil); r.Dropped {
			t.Errorf("Clean(%q) dropped (%s), want kept", text, r.Reason)
		}
	}
}

// Terms shorter than MinTermLen are protected too, but only as whole words.
func TestShortIdentityTerms(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity(KindNick, "Xq")
	s.SetIdentity("extra", "ö", "", "~")

	tests := []struct {
		text, redacted string
		drop           bool
	}{
		{"xq", "", true},
		{"olen XQ, moi", "olen moi", true},
		{"“xq”", "“”", true},
		{"xq5", "5", true},
		{"täällä ö asuu", "täällä asuu", true},
		{"Täällä Ö asuu", "Täällä asuu", true},
		{"x\x02q", "", true},
		{"exqs", "exqs", false},
		{"xqä äxq", "xqä äxq", false},
		{"hyöö öö työ", "hyöö öö työ", false},
		{"tavallinen viesti", "tavallinen viesti", false},
	}
	for _, tt := range tests {
		if r := s.Clean(tt.text, nil); r.Dropped != tt.drop {
			t.Errorf("Clean(%q) = %+v, want dropped: %v", tt.text, r, tt.drop)
		}
		if got := s.Redact(tt.text, nil); got != tt.redacted {
			t.Errorf("Redact(%q) = %q, want %q", tt.text, got, tt.redacted)
		}
	}
}

// Letters outside ASCII match in any case, and removing a term leaves the
// text around it intact.
func TestIdentityIgnoresUnicodeCase(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity("realname", "Matti Meikäläinen")
	s.SetIdentity("extra", "ÅBO", "σίσυφος")

	tests := []struct{ text, redacted string }{
		{"ÄÄ MATTI MEIKÄLÄINEN ÖÖ", "ÄÄ ÖÖ"},
		{"Ẑẞ åbo, Åland", "Ẑẞ Åland"},
		{"ΣΊΣΥΦΟΣ täällä", "täällä"},
		{"ÅB on eri", "ÅB on eri"},
	}
	for _, tt := range tests {
		if got := s.Redact(tt.text, nil); got != tt.redacted {
			t.Errorf("Redact(%q) = %q, want %q", tt.text, got, tt.redacted)
		}
		if r := s.Clean(tt.text, nil); r.Dropped != (tt.text != tt.redacted) {
			t.Errorf("Clean(%q) = %+v, want dropped only if it has a term", tt.text, r)
		}
	}
}

// Offsets in folded text must be valid in the original.
func TestFoldKeepsOffsets(t *testing.T) {
	for _, text := range []string{"ÄÖå [X]", "İıẞßſK", "a\xc3\xffÖ\xe2\x82", "ȺⱥΣσς", "\uFFFDÖ"} {
		if got := fold(text); len(got) != len(text) {
			t.Errorf("fold(%q) = %q: %d bytes, want %d", text, got, len(got), len(text))
		}
	}
}

func TestSetIdentityReplaces(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity("nick", "oldnick")
	s.SetIdentity("nick", "newnick")
	if r := s.Clean("oldnick", nil); r.Dropped {
		t.Error("old nick still filtered after replacement")
	}
	if r := s.Clean("newnick", nil); !r.Dropped {
		t.Error("new nick not filtered")
	}
}

func TestIPAddresses(t *testing.T) {
	s := NewScrubber(PolicyOff, 3)
	drop := []string{
		"osoite on 198.51.100.20",
		"192.0.2.1:6667",
		"yhdistä [2001:db8::1]:6697",
		"fe80::1%eth0",
		"::ffff:10.1.2.3",
		"2001:0db8:85a3:0000:0000:8a2e:0370:7334",
		"palvelin on 2001:db8::1.",
	}
	for _, text := range drop {
		if r := s.Clean(text, nil); !r.Dropped || r.Reason != "ip-address" {
			t.Errorf("Clean(%q) = %+v, want ip-address drop", text, r)
		}
	}
	keep := []string{
		"kello on 12:30:45",
		"versio 1.2.3",
		"suhde 3:2",
		"hymiö :: tai :)",
		"999.999.999.999 ei ole osoite",
	}
	for _, text := range keep {
		if r := s.Clean(text, nil); r.Dropped {
			t.Errorf("Clean(%q) dropped (%s), want kept", text, r.Reason)
		}
	}
}

func TestMemberNicksDrop(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	members := []string{"Pekka", "jo", "x_y"}
	if r := s.Clean("pekka: samaa mieltä", members); !r.Dropped {
		t.Error("member nick not dropped")
	}
	if r := s.Clean("jo nyt on kumma", members); r.Dropped {
		t.Error("nick shorter than minimum should be ignored")
	}
	if r := s.Clean("pekkala on paikka", members); r.Dropped {
		t.Error("nick as part of longer word should not match")
	}
	if r := s.Clean("x_y", members); !r.Dropped {
		t.Error("nick with special chars not dropped")
	}
}

func TestMemberNicksRedact(t *testing.T) {
	s := NewScrubber(PolicyRedact, 3)
	members := []string{"Pekka", "Liisa"}
	tests := map[string]string{
		"pekka: samaa mieltä":        "samaa mieltä",
		"kuten PEKKA ja liisa sanoi": "kuten ja sanoi",
		"pekka, liisa: moi":          "moi",
		"ei nickejä tässä":           "ei nickejä tässä",
	}
	for in, want := range tests {
		r := s.Clean(in, members)
		if r.Dropped || r.Text != want {
			t.Errorf("Clean(%q) = %+v, want %q", in, r, want)
		}
	}
	if r := s.Clean("pekka:", members); !r.Dropped {
		t.Error("message that is only a nick should be dropped")
	}
}

func TestMemberNicksOff(t *testing.T) {
	s := NewScrubber(PolicyOff, 3)
	if r := s.Clean("pekka: moi", []string{"pekka"}); r.Dropped || r.Text != "pekka: moi" {
		t.Errorf("got %+v", r)
	}
}

func TestEmpty(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	for _, text := range []string{"", "   ", "\x01\x01", "///"} {
		if r := s.Clean(text, nil); !r.Dropped {
			t.Errorf("Clean(%q) = %q, want dropped", text, r.Text)
		}
	}
}

func TestRedactIncoming(t *testing.T) {
	s := NewScrubber(PolicyOff, 3) // Redact ignores the member policy
	s.SetIdentity("nick", "vqx7m")
	s.SetIdentity("host", "dsl-1.isp.test")
	members := []string{"Pekka", "jo"}
	tests := map[string]string{
		"vqx7m: moi":                          "moi",
		"VQX7M, mitä kuuluu?":                 "mitä kuuluu?",
		"pekka sanoi että vqx7m on botti":     "sanoi että on botti",
		"se tulee dsl-1.ISP.test osoitteesta": "se tulee osoitteesta",
		"jo nyt on kumma":                     "jo nyt on kumma", // shorter than min nick length
		"tavallinen viesti":                   "tavallinen viesti",
		"vqx7m":                               "",
	}
	for in, want := range tests {
		if got := s.Redact(in, members); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}
