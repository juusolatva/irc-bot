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

// The bot's own nick is removed from incoming text wherever it occurs.
func TestRedactOwnNickAnywhere(t *testing.T) {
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
	}
	for in, want := range redact {
		check(in, want)
	}
	keep := []string{
		"pekkala on paikka",
		"xpekka",
		"pekka2",
		"kimmyt2",
		"tuolla on kylmä", // short nicks only match as such
		"tuon sen huomenna",
	}
	for _, in := range keep {
		check(in, in)
	}
}
