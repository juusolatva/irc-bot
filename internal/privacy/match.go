package privacy

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"ircbot/internal/irc"
)

// minInflectedLen is the shortest nick that is also matched with a Finnish
// ending. Shorter ones match ordinary words too often ("tuo" and "tuolla").
const minInflectedLen = 4

// endingRe matches what may follow a nick in a Finnish sentence, up to the
// end of the word: a case ending ("Pekkalle", "vqx7m:n", "vqx7mille"), a
// clitic ("Pekkako", "Pekkaltakin"), both or neither. Group 1 is the ending.
// Stem changes ("Pekka" -> "Pekalle") are not covered.
var endingRe = regexp.MustCompile(`(?i)^([:'’]?` +
	`(?:i?(?:n|t|a|ä|ta|tä|tta|ttä|na|nä|ksi|ssa|ssä|sta|stä|lla|llä|lta|ltä|lle|[aeiouyäö]n|h[aeiouyäö]n|seen)|i)?` +
	`(?:ko|kö|kin|kaan|kään|han|hän|pa|pä)?)(?:$|[^a-z])`)

// formattingRe matches IRC colour codes with their parameters. The digits
// are part of the code, not of the text that follows.
var formattingRe = regexp.MustCompile(`\x03(?:[0-9]{1,2}(?:,[0-9]{1,2})?)?|\x04(?:[0-9A-Fa-f]{6}(?:,[0-9A-Fa-f]{6})?)?`)

// stripInvisible removes everything a reader doesn't see but which would
// hide a term from the filter: IRC formatting, control characters and
// invisible Unicode characters. White space is kept.
func stripInvisible(text string) string {
	text = formattingRe.ReplaceAllString(text, "")
	return strings.Map(func(r rune) rune {
		if !unicode.IsSpace(r) && isInvisible(r) {
			return -1
		}
		return r
	}, text)
}

func isInvisible(r rune) bool {
	return unicode.IsControl(r) ||
		unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// foldedText is text with case differences removed: as IRC folds it, and for
// letters outside ASCII ("Ö") as Unicode does. Offsets are the same as in the
// original.
type foldedText string

func fold(text string) foldedText {
	folded := []byte(text)
	for i, r := range text {
		// Invalid bytes also decode to RuneError; they stay as they are.
		if r != utf8.RuneError {
			utf8.EncodeRune(folded[i:], foldRune(r))
		}
	}
	return foldedText(folded)
}

// foldRune returns the same rune for every case variant of r that is encoded
// in as many bytes. The few variants of another length ("ẞ" and "ß") stay
// distinct, because they would move the offsets.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		return irc.FoldRune(r)
	}
	folded := r
	for v := unicode.SimpleFold(r); v != r; v = unicode.SimpleFold(v) {
		if utf8.RuneLen(v) == utf8.RuneLen(r) {
			folded = min(folded, v)
		}
	}
	return folded
}

// term is something to look for in case-folded text.
type term struct {
	text foldedText
	// anywhere matches inside longer words too. Otherwise the term must not
	// touch other ASCII letters, except for a Finnish ending. Digits and
	// symbols are fine: "Pekka5" is not an ordinary word.
	anywhere bool
	// short terms must not touch any letter, ASCII or not: "ä" is not found
	// in "hyvää".
	short bool
}

// wordTerm matches nick-like terms as words and other terms (host names,
// real names with spaces) anywhere.
func wordTerm(text foldedText) term {
	return term{text: text, anywhere: !text.isNickLike()}
}

// find returns the first occurrence of t in folded at or after from,
// including any ending, or -1, -1.
func (t term) find(folded foldedText, from int) (start, end int) {
	for from <= len(folded) {
		i := strings.Index(string(folded[from:]), string(t.text))
		if i < 0 {
			break
		}
		start = from + i
		if end, ok := t.matchAt(folded, start); ok {
			return start, end
		}
		from = start + 1
	}
	return -1, -1
}

// matchAt checks the text around t.text at start. It returns where the match
// ends, including any ending.
func (t term) matchAt(folded foldedText, start int) (end int, ok bool) {
	end = start + len(t.text)
	n, wordEnds := t.ending(folded[end:])
	if t.anywhere {
		return end + n, true
	}
	before, _ := utf8.DecodeLastRuneInString(string(folded[:start]))
	return end + n, !t.joins(before) && wordEnds
}

// ending returns the length of the ending at the start of rest, and whether
// the word ends there.
func (t term) ending(rest foldedText) (int, bool) {
	if len(t.text) >= minInflectedLen {
		if m := endingRe.FindStringSubmatch(string(rest)); m != nil {
			return len(m[1]), true
		}
	}
	after, _ := utf8.DecodeRuneInString(string(rest))
	return 0, !t.joins(after)
}

// joins reports whether r next to the term makes it part of a longer word.
func (t term) joins(r rune) bool {
	if t.short {
		return unicode.IsLetter(r)
	}
	return isLetter(r)
}

func (t term) in(folded foldedText) bool {
	start, _ := t.find(folded, 0)
	return start >= 0
}

// remove removes every occurrence of t from text, along with an addressing
// suffix such as "nick:" or "nick,".
func (t term) remove(text string) string {
	folded := fold(text)
	var b strings.Builder
	pos := 0
	for {
		start, end := t.find(folded, pos)
		if start < 0 {
			break
		}
		b.WriteString(text[pos:start])
		pos = end
		if strings.IndexAny(text[pos:], ":,") == 0 {
			pos++
		}
	}
	b.WriteString(text[pos:])
	return b.String()
}

func isLetter(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func (f foldedText) isNickLike() bool {
	for _, r := range f {
		if !irc.IsNickChar(r) {
			return false
		}
	}
	return f != ""
}
