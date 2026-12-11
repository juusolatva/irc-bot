package chat

import (
	"strings"
	"testing"
	"time"

	"ircbot/internal/config"
)

func chatSettings() config.Chat {
	cfg := config.Default().Chat
	cfg.Enabled = true
	cfg.WakeWords = []string{"kahvi"}
	return cfg
}

// fixedRand returns the given values in turn, repeating the last.
func fixedRand(vals ...float64) func() float64 {
	i := 0
	return func() float64 {
		v := vals[min(i, len(vals)-1)]
		i++
		return v
	}
}

func TestHasWakeWord(t *testing.T) {
	ww := []string{"Kahvi", "hei botti"}
	yes := []string{"kahvi?", "KAHVIA kiitos", "mennäänkö kahville", "no hei botti mitä", "(kahvi)"}
	no := []string{"tee on parempaa", "pikakahvi", "hei bot"}
	for _, s := range yes {
		if !HasWakeWord(s, ww) {
			t.Errorf("HasWakeWord(%q) = false", s)
		}
	}
	for _, s := range no {
		if HasWakeWord(s, ww) {
			t.Errorf("HasWakeWord(%q) = true", s)
		}
	}
	if HasWakeWord("kahvi", nil) {
		t.Error("no wake words configured but matched")
	}
}

func TestGateWakeWord(t *testing.T) {
	s := chatSettings()
	s.ShortCooldown = 5 * time.Second
	now := time.Unix(10000, 0)
	g := NewGate(fixedRand(0.5))

	if tr, _ := g.Decide(&s, "kahvia kiitos", now); tr != TriggerWakeWord {
		t.Fatalf("trigger = %v, want wake-word", tr)
	}
	g.Record(now)
	// Within the short cooldown even a wake word is ignored.
	if tr, reason := g.Decide(&s, "kahvi!", now.Add(4*time.Second)); tr != TriggerNone || reason != "short cooldown" {
		t.Errorf("got %v (%s), want short cooldown", tr, reason)
	}
	if tr, _ := g.Decide(&s, "kahvi!", now.Add(5*time.Second)); tr != TriggerWakeWord {
		t.Errorf("after short cooldown: %v", tr)
	}
}

func TestGateChances(t *testing.T) {
	s := chatSettings()
	now := time.Unix(10000, 0)

	// Roll 0.1: above reply_chance (0.03) but below question_chance (0.15).
	g := NewGate(fixedRand(0.1))
	if tr, _ := g.Decide(&s, "tavallinen viesti", now); tr != TriggerNone {
		t.Errorf("plain message: %v, want none", tr)
	}
	if tr, _ := g.Decide(&s, "mitä mieltä olette?", now); tr != TriggerQuestion {
		t.Errorf("question: %v, want question", tr)
	}

	g = NewGate(fixedRand(0.01))
	if tr, _ := g.Decide(&s, "tavallinen viesti", now); tr != TriggerRandom {
		t.Errorf("low roll: %v, want random", tr)
	}
}

func TestGateCooldownAndFollowUp(t *testing.T) {
	s := chatSettings()
	now := time.Unix(10000, 0)
	g := NewGate(fixedRand(0))
	g.Record(now)

	// First message 30 s after our reply: follow-up.
	if tr, _ := g.Decide(&s, "niinpä", now.Add(30*time.Second)); tr != TriggerFollowUp {
		t.Errorf("got %v, want follow-up", tr)
	}
	g.Decide(&s, "joo", now.Add(31*time.Second))
	// Third message: no longer a follow-up, and the long cooldown applies.
	if tr, reason := g.Decide(&s, "ok", now.Add(32*time.Second)); tr != TriggerNone || reason != "cooldown" {
		t.Errorf("got %v (%s), want cooldown", tr, reason)
	}
	if tr, _ := g.Decide(&s, "ok", now.Add(6*time.Minute)); tr != TriggerRandom {
		t.Errorf("after cooldown: %v", tr)
	}
}

func TestGateFastAnswersKeepFollowUpSlots(t *testing.T) {
	s := chatSettings()
	s.ShortCooldown = 5 * time.Second
	now := time.Unix(10000, 0)
	g := NewGate(fixedRand(0))
	g.Record(now)

	// Quick answers within the short cooldown get no reply...
	for _, d := range []time.Duration{2 * time.Second, 4 * time.Second} {
		if tr, reason := g.Decide(&s, "heh", now.Add(d)); tr != TriggerNone || reason != "short cooldown" {
			t.Errorf("at %v: got %v (%s), want short cooldown", d, tr, reason)
		}
	}
	// ...but don't use up the two follow-up slots.
	for _, d := range []time.Duration{6 * time.Second, 9 * time.Second} {
		if tr, _ := g.Decide(&s, "niinpä", now.Add(d)); tr != TriggerFollowUp {
			t.Errorf("at %v: got %v, want follow-up", d, tr)
		}
	}
	if tr, reason := g.Decide(&s, "ok", now.Add(12*time.Second)); tr != TriggerNone || reason != "cooldown" {
		t.Errorf("third message: got %v (%s), want cooldown", tr, reason)
	}
}

func TestGateHourlyLimitAndDisabled(t *testing.T) {
	s := chatSettings()
	s.MaxRepliesPerHour = 2
	now := time.Unix(10000, 0)
	g := NewGate(fixedRand(0))
	g.Record(now.Add(-50 * time.Minute))
	g.Record(now.Add(-10 * time.Minute))
	if tr, reason := g.Decide(&s, "kahvi", now); tr != TriggerNone || reason != "hourly limit" {
		t.Errorf("got %v (%s), want hourly limit", tr, reason)
	}
	if tr, _ := g.Decide(&s, "kahvi", now.Add(15*time.Minute)); tr != TriggerWakeWord {
		t.Errorf("after an old reply expired: %v", tr)
	}

	s.Enabled = false
	if tr, _ := NewGate(fixedRand(0)).Decide(&s, "kahvi", now); tr != TriggerNone {
		t.Error("disabled chat replied")
	}
}

func TestHistory(t *testing.T) {
	h := NewHistory(3, time.Hour)
	now := time.Unix(10000, 0)
	for i, txt := range []string{"a", "b", "c", "d"} {
		h.Add(Line{Text: txt, Time: now.Add(time.Duration(i) * time.Minute)})
	}
	got := h.Recent(now.Add(5 * time.Minute))
	if len(got) != 3 || got[0].Text != "b" {
		t.Errorf("recent = %+v", got)
	}
	if got := h.Recent(now.Add(time.Hour + 150*time.Second)); len(got) != 1 || got[0].Text != "d" {
		t.Errorf("age limit: %+v", got)
	}
	h.Configure(1, time.Hour)
	if h.Len() != 1 {
		t.Errorf("len after shrink = %d", h.Len())
	}
	h.Clear()
	if h.Len() != 0 {
		t.Error("not cleared")
	}
}

func TestCleanReply(t *testing.T) {
	tests := map[string]string{
		"moi vaan":                            "moi vaan",
		"  Sinä: moi vaan  ":                  "moi vaan",
		`"lainausmerkeissä"`:                  "lainausmerkeissä",
		"“kaarevissa”":                        "kaarevissa",
		`hän sanoi "joo" ja lähti`:            `hän sanoi "joo" ja lähti`,
		"**lihavoitu** ja `koodi`":            "lihavoitu ja koodi",
		"- listan kohta":                      "listan kohta",
		"rivi yksi\nrivi kaksi":               "rivi yksi rivi kaksi",
		"<think>pohdintaa</think>\n\nvastaus": "vastaus",
		"-":                                   "",
		" — ":                                 "",
		"":                                    "",
		"Joku: Sinä: tupla":                   "tupla",
		// Seen from ministral-3: a meta note after the message.
		"kalliita sitä, mutta mitäs menosta? 😅\n\n*(ei viestiä)*": "kalliita sitä, mutta mitäs menosta?",
	}
	for in, want := range tests {
		if got := CleanReply(in, 300); got != want {
			t.Errorf("CleanReply(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripEmoji(t *testing.T) {
	removed := map[string]string{
		"hyvä idea 😄 joo":    "hyvä idea  joo", // CleanReply collapses spaces
		"hyvä 👍.":            "hyvä.",
		"no niin! 🎉🎉":        "no niin! ",
		"✨ uusi juttu ✨":     " uusi juttu ",
		"kiitti ❤️":          "kiitti ",
		"joo 👍🏽":             "joo ",
		"perhe 👨‍👩‍👧 kotona": "perhe  kotona",
		"lippu 🇫🇮 salkoon":   "lippu  salkoon",
		"valmis ✅, seuraava": "valmis, seuraava",
		"aamu ☕ ja ⏰ soi ⭐":  "aamu  ja  soi ",
		"numero 1️⃣ tähän":   "numero 1 tähän",
		"🤔":                  "",
	}
	for in, want := range removed {
		if got := stripEmoji(in); got != want {
			t.Errorf("stripEmoji(%q) = %q, want %q", in, got, want)
		}
	}
	kept := []string{
		"joo :) ja :D ja ;-) ja <3 ja ^^ ja xD",
		"mitä ? kirjoitti noin , ihan tahallaan",
		"hinta 5 € → 10 €, © ja ™ ja ° ja ½",
		"äöå ÄÖÅ ß é ñ ž",
		"nuoli ← → ↑ ↓ ja ▪ ja •",
	}
	for _, in := range kept {
		if got := stripEmoji(in); got != in {
			t.Errorf("stripEmoji(%q) = %q, want unchanged", in, got)
		}
	}
	if got := CleanReply("hyvä idea 😄 joo 👍.", 300); got != "hyvä idea joo." {
		t.Errorf("CleanReply with emoji = %q", got)
	}
	if got := CleanReply("😂😂", 300); got != "" {
		t.Errorf("CleanReply with only emoji = %q, want empty", got)
	}
}

func TestForeignLetter(t *testing.T) {
	latin := []string{"Latin"}
	blocked := map[string]rune{
		"voi ei, tuo on kyllä aika kovaa मीटtiä.": 'म',
		"no moi привет":                           'п',
		"hyvää 你好":                                '你',
		"kahvi on καλό":                           'κ',
	}
	for text, want := range blocked {
		if r, ok := ForeignLetter(text, latin); !ok || r != want {
			t.Errorf("ForeignLetter(%q) = %q, %v; want %q", text, r, ok, want)
		}
	}
	// Finnish and other Latin letters, digits, punctuation, symbols, emoji
	// and combining marks pass.
	for _, text := range []string{
		"Äiti söi öljyä ja Åke joi kahvia",
		"crème brûlée, façade, Straße, Ærø, łódź",
		"klo 14:37 maksoi 3,50 € (ehkä) – ok? 100% 😄 ☕ ♥ → ✓",
		"e\u0301 a\u0308",
		"",
	} {
		if r, ok := ForeignLetter(text, latin); ok {
			t.Errorf("ForeignLetter(%q) flagged %q", text, r)
		}
	}
	if _, ok := ForeignLetter("no moi привет", []string{"Latin", "Cyrillic"}); ok {
		t.Error("Cyrillic flagged although allowed")
	}
}

func TestCleanReplyTruncates(t *testing.T) {
	long := "Ensimmäinen lause on tässä. Toinen lause jatkuu pitkään ja pitkään ilman loppua"
	if got := CleanReply(long, 50); got != "Ensimmäinen lause on tässä." {
		t.Errorf("sentence cut: %q", got)
	}
	words := strings.Repeat("sana ", 30)
	got := CleanReply(words, 32)
	if len([]rune(got)) > 32 || strings.HasSuffix(got, " ") || strings.HasSuffix(got, "san") {
		t.Errorf("word cut: %q", got)
	}
	if got := CleanReply(strings.Repeat("ä", 100), 10); got != strings.Repeat("ä", 10) {
		t.Errorf("rune cut: %q", got)
	}
}

func TestPrompts(t *testing.T) {
	lines := []Line{
		{Text: "moi"},
		{Text: "keittää kahvia", Action: true},
		{Text: "heippa", Own: true},
	}
	msgs := ReplyMessages(Prompt{WakeWords: []string{"kahvi"}}, lines, TriggerWakeWord)
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[1].Role != "user" {
		t.Fatalf("messages = %+v", msgs)
	}
	sys, user := msgs[0].Content, msgs[1].Content
	for _, want := range []string{DefaultPersona, "anonyymi", `"kahvi"`} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	for _, want := range []string{"Joku: moi\n", "Joku: * keittää kahvia\n", "Sinä: heippa\n", "osoitettu sinulle"} {
		if !strings.Contains(user, want) {
			t.Errorf("user prompt lacks %q:\n%s", want, user)
		}
	}

	custom := SystemPrompt(Prompt{Persona: "Olet merirosvo."})
	if !strings.HasPrefix(custom, "Olet merirosvo.") || !strings.Contains(custom, "Säännöt:") {
		t.Errorf("custom persona prompt = %q", custom)
	}
	if strings.Contains(custom, "puhutellaan") {
		t.Error("wake word sentence without wake words")
	}
	if strings.Contains(custom, DefaultPersona) {
		t.Error("custom persona prompt still has the built-in persona")
	}
}

// The prompt texts are plain files that are easy to edit; these checks keep
// them in step with the code that depends on their wording.
func TestPromptFiles(t *testing.T) {
	// Privacy rules that must survive edits to prompts/rules.txt
	// (AGENTS.md, privacy invariants 1 and 6).
	for _, want := range []string{"anonyymi", "nimimerkki", "älä väitä olevasi ihminen"} {
		if !strings.Contains(rules, want) {
			t.Errorf("prompts/rules.txt lacks %q", want)
		}
	}
	if !strings.Contains(wakeWordsLine, wakeWordsPlaceholder) {
		t.Errorf("prompts/wake_words.txt lacks %s", wakeWordsPlaceholder)
	}
	sys := SystemPrompt(Prompt{WakeWords: []string{"kahvi", "tee"}})
	if strings.Contains(sys, wakeWordsPlaceholder) || !strings.Contains(sys, `"kahvi" tai "tee"`) {
		t.Errorf("wake words not filled in:\n%s", sys)
	}
	// Transcript writes these labels; the header has to explain them.
	for _, label := range []string{`"Joku:"`, `"Sinä:"`} {
		if !strings.Contains(transcriptHeader, label) {
			t.Errorf("prompts/transcript_header.txt does not explain %s", label)
		}
	}
	// JudgeSaysYes has to understand the answer the question asks for.
	if !strings.Contains(judgeQuestion, "KYLLÄ") || !JudgeSaysYes("KYLLÄ") {
		t.Errorf("prompts/judge.txt and JudgeSaysYes disagree: %q", judgeQuestion)
	}
	// CleanReply treats "-" as nothing to say; the rules must offer it.
	if !strings.HasSuffix(rules, "-") || CleanReply("-", 300) != "" {
		t.Error("prompts/rules.txt no longer ends with the \"-\" for nothing to say")
	}
}

func TestPromptInstructions(t *testing.T) {
	const inst = "Älä kysele jatkuvasti."
	for _, persona := range []string{"", "Olet merirosvo."} {
		sys := SystemPrompt(Prompt{Persona: persona, Instructions: "  " + inst + "\n"})
		want := persona
		if want == "" {
			want = DefaultPersona
		}
		// Persona first, then the instructions, then the fixed rules, which
		// must stay in the prompt and come last.
		p, i, r := strings.Index(sys, want), strings.Index(sys, inst), strings.Index(sys, "Säännöt:")
		if p != 0 || i <= p || r <= i {
			t.Errorf("persona %q: order persona=%d instructions=%d rules=%d:\n%s", persona, p, i, r, sys)
		}
		if !strings.Contains(sys, want+"\n\n"+inst+"\n\n") {
			t.Errorf("instructions not trimmed into their own paragraph:\n%s", sys)
		}
	}
	if sys := SystemPrompt(Prompt{Instructions: " \n"}); strings.Contains(sys, DefaultPersona+"\n\n\n") {
		t.Errorf("blank instructions left an empty paragraph:\n%s", sys)
	}
}

func TestJudgeSaysYes(t *testing.T) {
	for _, a := range []string{"KYLLÄ", "kyllä.", " Yes", `"Kyllä"`, "**KYLLÄ**"} {
		if !JudgeSaysYes(a) {
			t.Errorf("JudgeSaysYes(%q) = false", a)
		}
	}
	for _, a := range []string{"EI", "ei kiitos", "", "no", "en tiedä, kyllä kai"} {
		if JudgeSaysYes(a) {
			t.Errorf("JudgeSaysYes(%q) = true", a)
		}
	}
}
