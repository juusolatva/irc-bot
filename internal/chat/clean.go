package chat

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"ircbot/internal/llm"
)

var (
	// Speaker labels the model may copy from the transcript format.
	speakerPrefixRe = regexp.MustCompile(`(?i)^(sinä|joku|minä|vastaus|viesti|you|me|reply|assistant|bot)\s*:\s*`)
	bulletPrefixRe  = regexp.MustCompile(`^([>\-*•]|#+)\s+`)
	markdownRe      = regexp.MustCompile("\\*\\*|__|`")
	paragraphRe     = regexp.MustCompile(`\n\s*\n`)
	// A space left before punctuation where an emoji was removed.
	spaceBeforePunctRe = regexp.MustCompile(`\s+([.,!?])`)
)

var quotePairs = [][2]string{
	{`"`, `"`}, {"“", "”"}, {"”", "”"}, {"„", "“"}, {"„", "”"}, {"'", "'"}, {"«", "»"}, {"»", "«"},
}

// CleanReply turns a raw model answer into a single chat message, or ""
// if there is nothing to say. The privacy filter runs after this.
func CleanReply(text string, maxChars int) string {
	text = llm.StripReasoning(text)
	text = strings.ReplaceAll(text, "\r\n", "\n")

	// Only the first paragraph: models sometimes add notes or alternatives.
	for _, p := range paragraphRe.Split(text, -1) {
		if strings.TrimSpace(p) != "" {
			text = p
			break
		}
	}
	text = strings.Join(strings.Fields(stripEmoji(text)), " ")

	for {
		before := text
		text = speakerPrefixRe.ReplaceAllString(text, "")
		text = bulletPrefixRe.ReplaceAllString(text, "")
		text = strings.TrimSpace(text)
		if text == before {
			break
		}
	}
	text = markdownRe.ReplaceAllString(text, "")
	text = stripQuotes(strings.TrimSpace(text))

	switch strings.Trim(text, " .") {
	case "", "-", "–", "—":
		return ""
	}
	return truncate(text, maxChars)
}

// ForeignLetter returns the first letter in text that belongs to none of
// the given Unicode scripts (names as in unicode.Scripts, e.g. "Latin").
// Small multilingual models sometimes slip a token from another language
// into a word ("kovaa मीटtiä"); such a reply is garbled, not just
// decorated. Digits, punctuation, symbols and emoji are not letters, and
// combining marks are Inherited, so they always pass.
func ForeignLetter(text string, scripts []string) (rune, bool) {
	for _, r := range text {
		if !unicode.IsLetter(r) || unicode.Is(unicode.Common, r) || unicode.Is(unicode.Inherited, r) {
			continue
		}
		ok := false
		for _, name := range scripts {
			if t := unicode.Scripts[name]; t != nil && unicode.Is(t, r) {
				ok = true
				break
			}
		}
		if !ok {
			return r, true
		}
	}
	return 0, false
}

// stripEmoji removes emoji, which look out of place on IRC, together with
// the invisible characters that build emoji sequences (variation
// selectors, skin tones, joiners, tags). Text emoticons such as :) stay.
// If anything was removed, a space left before punctuation is dropped too
// ("hyvä 👍." becomes "hyvä."). A reply that was only emoji becomes "".
func stripEmoji(s string) string {
	var b strings.Builder
	removed, inSequence := false, false
	for _, r := range s {
		switch {
		case isEmoji(r):
			removed, inSequence = true, true
		case r == '\uFE0F' || r == '\uFE0E' || r == '\u20E3' || (r >= 0xE0020 && r <= 0xE007F):
			// Presentation selectors, keycap and tags mean nothing
			// without an emoji, so they go even when stray.
			removed = true
		case r == '\u200D' && inSequence:
			// Zero width joiner inside an emoji sequence. Elsewhere it
			// can matter (some scripts use it), so it is kept.
		default:
			inSequence = false
			b.WriteRune(r)
		}
	}
	if !removed {
		return s
	}
	return spaceBeforePunctRe.ReplaceAllString(b.String(), "$1")
}

// isEmoji reports whether r is an emoji or pictograph. Go's unicode
// package has no Extended_Pictographic property, so these are the blocks
// and code points where emoji live. Arrows, geometric shapes and ©®™ are
// left alone: they are older symbols that also appear in plain text.
func isEmoji(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF: // pictographs, emoticons, flags, skin tones
		return true
	case r >= 0x2600 && r <= 0x27BF: // miscellaneous symbols, dingbats (☀ ❤ ✨ ✅)
		return true
	case r == 0x231A, r == 0x231B, r >= 0x23E9 && r <= 0x23FA: // ⌚ ⌛ ⏰ ⏳
		return true
	case r == 0x2B1B, r == 0x2B1C, r == 0x2B50, r == 0x2B55: // ⬛ ⬜ ⭐ ⭕
		return true
	case r == 0x3030, r == 0x303D, r == 0x3297, r == 0x3299: // 〰 〽 ㊗ ㊙
		return true
	}
	return false
}

func stripQuotes(s string) string {
	for _, q := range quotePairs {
		if len(s) > len(q[0])+len(q[1]) && strings.HasPrefix(s, q[0]) && strings.HasSuffix(s, q[1]) {
			inner := s[len(q[0]) : len(s)-len(q[1])]
			// Don't strip if the quote characters also appear inside;
			// they're probably part of the text.
			if !strings.Contains(inner, q[0]) && !strings.Contains(inner, q[1]) {
				return strings.TrimSpace(inner)
			}
		}
	}
	return s
}

// truncate shortens s to at most maxChars runes, preferring to end at a
// sentence, then at a word.
func truncate(s string, maxChars int) string {
	if maxChars <= 0 || utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	runes := []rune(s)
	cut := string(runes[:maxChars])
	if i := strings.LastIndexAny(cut, ".!?"); i >= len(cut)/2 {
		return cut[:i+1]
	}
	if i := strings.LastIndexByte(cut, ' '); i >= len(cut)/2 {
		return strings.TrimRight(cut[:i], " ,;:")
	}
	return cut
}
