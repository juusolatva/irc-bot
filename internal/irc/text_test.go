package irc

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDecodeLine(t *testing.T) {
	if got := DecodeLine([]byte("hyvää päivää")); got != "hyvää päivää" {
		t.Errorf("utf-8: got %q", got)
	}
	latin1 := []byte{'h', 'y', 'v', 0xe4, 0xe4, ' ', 0xf6, 0xe5}
	if got := DecodeLine(latin1); got != "hyvää öå" {
		t.Errorf("latin-1: got %q", got)
	}
}

func TestFoldCase(t *testing.T) {
	if !EqualFold("Nick[A]", "nick{a}") {
		t.Error("brackets should fold")
	}
	if !EqualFold(`a\b~`, "a|b^") {
		t.Error(`\ and ~ should fold`)
	}
	if EqualFold("ä", "Ä") {
		t.Error("non-ASCII letters are not folded by rfc1459")
	}
}

func TestSplitText(t *testing.T) {
	text := strings.Repeat("sana ", 100)
	chunks := SplitText(text, 50)
	for _, c := range chunks {
		if len(c) > 50 {
			t.Errorf("chunk too long: %d", len(c))
		}
		if strings.HasPrefix(c, " ") || strings.HasSuffix(c, " ") {
			t.Errorf("chunk not trimmed: %q", c)
		}
	}
	if got := strings.Join(chunks, " "); got != strings.TrimSpace(text) {
		t.Errorf("rejoined text = %q, want %q", got, strings.TrimSpace(text))
	}
}

func TestSplitTextUTF8(t *testing.T) {
	text := strings.Repeat("ä", 100) // 200 bytes, no spaces
	chunks := SplitText(text, 33)
	var total int
	for _, c := range chunks {
		if !utf8.ValidString(c) {
			t.Fatalf("invalid utf-8 chunk %q", c)
		}
		if len(c) > 33 {
			t.Errorf("chunk too long: %d", len(c))
		}
		total += utf8.RuneCountInString(c)
	}
	if total != 100 {
		t.Errorf("lost runes: %d", total)
	}
}

func TestSplitTextShort(t *testing.T) {
	if got := SplitText("  moi  ", 100); len(got) != 1 || got[0] != "moi" {
		t.Errorf("got %q", got)
	}
	if got := SplitText("   ", 100); len(got) != 0 {
		t.Errorf("got %q, want none", got)
	}
	// A limit smaller than one character is raised instead of looping.
	if got := SplitText("ääää", 1); strings.Join(got, "") != "ääää" {
		t.Errorf("tiny limit: got %q", got)
	}
}

func TestIsNickChar(t *testing.T) {
	const allowed = "azAZ09-_[]{}\\|^`"
	for _, r := range allowed + " !@#:,.~ä\x00" {
		if got, want := IsNickChar(r), strings.ContainsRune(allowed, r); got != want {
			t.Errorf("IsNickChar(%q) = %v, want %v", r, got, want)
		}
	}
}
