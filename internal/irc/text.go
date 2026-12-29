package irc

import (
	"strings"
	"unicode/utf8"
)

// DecodeLine converts raw bytes from the server into a string. Valid UTF-8 is
// used as-is; anything else is treated as ISO-8859-1 / Windows-1252 style
// 8-bit text, which is still common on older (e.g. Finnish IRCnet) channels.
// ä, ö and å have the same code points in Latin-1 and Unicode, so the simple
// byte-to-rune mapping handles them correctly.
func DecodeLine(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

// FoldCase lower-cases a nick or channel name using the rfc1459 casemapping,
// in which []\~ are the upper-case forms of {}|^. IRCnet uses this mapping.
func FoldCase(s string) string { return strings.Map(FoldRune, s) }

// FoldRune is FoldCase for one character.
func FoldRune(r rune) rune {
	switch r {
	case '[':
		return '{'
	case ']':
		return '}'
	case '\\':
		return '|'
	case '~':
		return '^'
	}
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

// EqualFold reports whether two nicks or channel names are equal under the
// rfc1459 casemapping.
func EqualFold(a, b string) bool {
	return FoldCase(a) == FoldCase(b)
}

// IsNickChar reports whether r can appear in an IRC nickname.
func IsNickChar(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("-_[]{}\\|^`", r)
}

// SplitText splits text into chunks of at most maxBytes bytes, preferring to
// break at spaces and never splitting a UTF-8 sequence. maxBytes values below
// utf8.UTFMax are raised to utf8.UTFMax.
func SplitText(text string, maxBytes int) []string {
	if maxBytes < utf8.UTFMax {
		maxBytes = utf8.UTFMax
	}
	text = strings.TrimSpace(text)
	var chunks []string
	for len(text) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		if sp := strings.LastIndexByte(text[:cut], ' '); sp > maxBytes/2 {
			cut = sp
		}
		chunk := strings.TrimSpace(text[:cut])
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		text = strings.TrimSpace(text[cut:])
	}
	if text != "" {
		chunks = append(chunks, text)
	}
	return chunks
}
