package privacy

import "testing"

// hidden are ways to write the nick vqx7m so that readers still see it.
var hidden = []string{
	"\x02vqx7m\x02", "\x0304vqx7m\x03", "\x034,12vqx7m", "\x04ff0000vqx7m", "v\x02qx7m", "vq\x0304x7m",
	"vq\u200bx7m", "vq\u200dx7m", "vq\u200fx7m", "vq\u2060x7m", "vq\ufeffx7m", "vq\u00adx7m",
	"vq\u034fx7m", "vq\ufe0fx7m",
}

func TestHiddenCharactersDontHideNicks(t *testing.T) {
	own := NewScrubber(PolicyDrop, 3)
	own.SetIdentity(KindNick, "vqx7m")
	member := NewScrubber(PolicyDrop, 3)
	for _, nick := range hidden {
		text := "moi " + nick + " mitä"
		if got := own.Redact(text, nil); got != "moi mitä" {
			t.Errorf("own nick: Redact(%q) = %q", text, got)
		}
		if got := member.Redact(text, []string{"vqx7m"}); got != "moi mitä" {
			t.Errorf("member: Redact(%q) = %q", text, got)
		}
		if r := own.Clean(text, nil); !r.Dropped {
			t.Errorf("own nick: Clean(%q) = %q, want dropped", text, r.Text)
		}
		if r := member.Clean(text, []string{"vqx7m"}); !r.Dropped {
			t.Errorf("member: Clean(%q) = %q, want dropped", text, r.Text)
		}
	}
}

func TestHiddenCharactersDontHideHost(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity("host", "dsl-1.isp.test")
	s.SetIdentity("realname", "Matti Meikäläinen")
	for _, text := range []string{"dsl-1.\u200disp.test", "Matti  \x02Meikäläinen"} {
		if got := s.Redact(text, nil); got != "" {
			t.Errorf("Redact(%q) = %q", text, got)
		}
	}
}

// The bot's own nick is found wherever it occurs, in both directions.
func TestOwnNickAnywhere(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity(KindConfigNick, "vqx7m")
	tests := map[string]string{
		"vqx7m_ moi":           "_ moi",
		"xvqx7m moi":           "x moi",
		"vqx7m2 moi":           "2 moi",
		"vqx7mlle terveisiä":   "terveisiä",
		"vqx7m:lle terveisiä":  "terveisiä",
		"onko vqx7mkin täällä": "onko täällä",
		"vqvqx7mx7m moi":       "moi", // removal must not create the nick
		"tavallinen viesti":    "tavallinen viesti",
	}
	for in, want := range tests {
		if got := s.Redact(in, nil); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
		if r := s.Clean(in, nil); r.Dropped != (in != want) {
			t.Errorf("Clean(%q) = %+v, want dropped %v", in, r, in != want)
		}
	}
}

// Every character allowed in a nick, next to a nick.
func TestNickNextToNickCharacters(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity(KindNick, "vqx7m")
	members := []string{"Pekka"}
	texts := []string{"zvqx7m", "vqx7mz"} // letters: only the bot's own nick
	for _, c := range "-_[]{}\\|^`0123456789" {
		for _, nick := range []string{"vqx7m", "Pekka"} {
			texts = append(texts, nick+string(c), string(c)+nick)
		}
	}
	for _, text := range texts {
		if got := s.Redact(text, members); len(got) > 1 {
			t.Errorf("Redact(%q) = %q", text, got)
		}
		if r := s.Clean(text, members); !r.Dropped {
			t.Errorf("Clean(%q) = %q, want dropped", text, r.Text)
		}
	}
}

func TestMemberNickForms(t *testing.T) {
	s := NewScrubber(PolicyDrop, 3)
	members := []string{"Pekka", "Kimmy", "Markus", "tuo"}
	// check checks that Redact turns in into want, and that Clean drops in
	// exactly when that changes it.
	check := func(in, want string) {
		t.Helper()
		if got := s.Redact(in, members); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
		if r := s.Clean(in, members); r.Dropped != (in != want) {
			t.Errorf("Clean(%q) = %+v, want dropped %v", in, r, in != want)
		}
	}
	redact := map[string]string{
		"Pekkalle terveisiä":     "terveisiä",
		"PEKKALTAKIN tuli":       "tuli",
		"onko Pekkako siellä":    "onko siellä",
		"pekka:n kone":           "kone",
		"kimmyllä on":            "on",
		"markusille ja markusin": "ja",
		"pekka_ moi":             "_ moi",
		"|pekka| moi":            "|| moi",
		"pekka5 moi":             "5 moi",
		"5pekka moi":             "5 moi",
	}
	for in, want := range redact {
		check(in, want)
	}
	keep := []string{
		"pekkala on paikka",
		"xpekka",
		"pekkab",
		"tuolla on kylmä", // short nicks only match as such
		"tuon sen huomenna",
	}
	for _, in := range keep {
		check(in, in)
	}
}

// Removing a member's nick must not leave text that is itself protected.
func TestRedactPolicyRechecksResult(t *testing.T) {
	s := NewScrubber(PolicyRedact, 3)
	s.SetIdentity(KindNick, "vq__x7m")
	for _, text := range []string{
		"olen vq_Pekka_x7m",      // leaves vq__x7m
		"osoite 192.0.2.Pekka:1", // leaves 192.0.2.1
	} {
		if r := s.Clean(text, []string{"Pekka"}); !r.Dropped {
			t.Errorf("Clean(%q) = %q, want dropped", text, r.Text)
		}
	}
}

// Identity terms are cleaned like the text they are compared with.
func TestIdentityTermsAreNormalised(t *testing.T) {
	const name = "Matti  Meikä\u00adläinen"
	s := NewScrubber(PolicyDrop, 3)
	s.SetIdentity("realname", name)
	for _, text := range []string{name, "Matti Meikäläinen"} {
		if got := s.Redact(text, nil); got != "" {
			t.Errorf("Redact(%q) = %q", text, got)
		}
		if r := s.Clean(text, nil); !r.Dropped {
			t.Errorf("Clean(%q) = %q, want dropped", text, r.Text)
		}
	}
}

// Of overlapping nicks the longest is removed first, whatever their order.
func TestOverlappingNicks(t *testing.T) {
	s := NewScrubber(PolicyRedact, 3)
	for _, members := range [][]string{{"Pekka", "Pekka_"}, {"Pekka_", "Pekka"}} {
		if got := s.Redact("moi Pekka_ taas", members); got != "moi taas" {
			t.Errorf("%q: Redact = %q", members, got)
		}
		if r := s.Clean("moi Pekka_ taas", members); r.Text != "moi taas" {
			t.Errorf("%q: Clean = %q", members, r.Text)
		}
	}
}
