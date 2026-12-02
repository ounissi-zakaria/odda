package scanner

import (
	"testing"
	"unicode/utf8"
)

func TestMatchKeepsLeftContext(t *testing.T) {
	cases := []struct {
		name, src, text string
		pos             int
		want            bool
	}{
		{"lookbehind sees the preceding text", `(?<=token=)abc`, "x token=abc", 8, true},
		{"negated lookbehind sees the preceding text", `(?<!token=)abc`, "token=abc", 6, false},
		{"negated lookbehind elsewhere", `(?<!token=)abc`, "x abc", 2, true},
		{"negated lookbehind satisfied before the candidate", `(?<!token=)abc`, "x token=abc", 8, false},
		{"lookbehind on a backreference pattern", `(?<=\()(a+)\1`, "x(aa)", 2, true},
		{"word boundary inside a word", `\babc`, "xabc", 1, false},
		{"word boundary at a real boundary", `\babc`, "x abc", 2, true},
		{"RE2 word boundary is ASCII, so a non-ASCII letter is a boundary", `\babc`, "éabc", 1, true},
		{"caret away from the text start", `^abc`, "xabc", 1, false},
		{"caret at the text start", `^abc`, "abc", 0, true},
		{"multiline caret after a newline", `(?m)^abc`, "x\nabc", 2, true},
		{"multiline caret after a non-newline", `(?m)^abc`, "xabc", 1, false},
		{"backreference match away from the start", `(a)\1`, "xaay", 1, true},
		{"at the end of the text", `x?`, "ab", 2, true},
	}
	for _, c := range cases {
		p, err := CompilePattern(c.src)
		if err != nil {
			t.Fatalf("%s: compile: %v", c.name, err)
		}
		m, err := p.Match(c.text, c.pos)
		if err != nil {
			t.Fatalf("%s: match: %v", c.name, err)
		}
		if got := m != nil; got != c.want {
			t.Errorf("%s: Match(%q, %d) = %v, want %v", c.name, c.text, c.pos, got, c.want)
			continue
		}
		if m != nil {
			if want := utf8.RuneCountInString(c.text[:m.bstart]); want != c.pos {
				t.Errorf("%s: match starts at rune %d, want %d", c.name, want, c.pos)
			}
		}
		spans, err := p.FindAll(c.text)
		if err != nil {
			t.Fatalf("%s: find all: %v", c.name, err)
		}
		for pos := 0; pos <= utf8.RuneCountInString(c.text); pos++ {
			at, err := p.Match(c.text, pos)
			if err != nil {
				t.Fatalf("%s: match at %d: %v", c.name, pos, err)
			}
			inAll := false
			for _, s := range spans {
				if s.Start == pos {
					inAll = true
				}
			}
			if (at != nil) != inAll {
				t.Errorf("%s: Match at %d = %v but FindAll starts a match there = %v (spans %v)", c.name, pos, at != nil, inAll, spans)
			}
		}
	}
}
