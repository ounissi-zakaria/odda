package scanner

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dlclark/regexp2/v2"
)

// See ADR-0037.
const matchTimeout = 5 * time.Second

var errMatchTimeout = errors.New("match timed out")

type Pattern struct {
	Source string
	expr   string
	gates  gate
	re     *regexp.Regexp
	r2     *regexp2.Regexp
}

func CompilePattern(src string) (*Pattern, error) {
	return compilePattern(src, false)
}

func CompileMultiline(src string) (*Pattern, error) {
	return compilePattern(src, true)
}

func compilePattern(src string, multiline bool) (*Pattern, error) {
	g := literalGates(src)
	re2Src, r2Src := translatePattern(src)
	expr := re2Src
	opts := []regexp2.CompileOption{}
	if multiline {
		expr = "(?m)" + re2Src
		opts = append(opts, regexp2.Multiline)
	}
	re, reErr := regexp.Compile(expr)
	if reErr == nil {
		return &Pattern{Source: src, expr: expr, gates: g, re: re}, nil
	}
	r2, r2Err := regexp2.Compile(r2Src, opts...)
	if r2Err != nil {
		return nil, fmt.Errorf("invalid pattern %q: %v", src, r2Err)
	}
	r2.MatchTimeout = matchTimeout
	return &Pattern{Source: src, expr: expr, gates: g, r2: r2}, nil
}

func translatePattern(src string) (re2, r2 string) {
	var a, b strings.Builder
	a.Grow(len(src))
	b.Grow(len(src))
	inClass := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) {
			if n := src[i+1]; n == 'Z' && !inClass {
				a.WriteString(`\z`)
				b.WriteString(`\z`)
			} else {
				a.WriteByte(c)
				a.WriteByte(n)
				b.WriteByte(c)
				b.WriteByte(n)
			}
			i++
			continue
		}
		if !inClass && c == '(' {
			switch {
			case strings.HasPrefix(src[i:], "(?P<"):
				a.WriteString("(?P<")
				b.WriteString("(?<")
				i += 3
				continue
			case strings.HasPrefix(src[i:], "(?P="):
				end := strings.IndexByte(src[i+4:], ')')
				if end < 0 {
					a.WriteString(src[i:])
					b.WriteString(src[i:])
					return a.String(), b.String()
				}
				a.WriteString(src[i : i+4+end+1])
				b.WriteString(`\k<` + src[i+4:i+4+end] + ">")
				i += 4 + end
				continue
			}
		}
		if c == '[' && !inClass {
			inClass = true
		} else if c == ']' && inClass {
			inClass = false
		}
		a.WriteByte(c)
		b.WriteByte(c)
	}
	return a.String(), b.String()
}

func matchErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "match timeout after") {
		return errMatchTimeout
	}
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	return errors.New(msg)
}

func (p *Pattern) GroupNames() []string {
	var names []string
	if p.re != nil {
		for _, n := range p.re.SubexpNames()[1:] {
			if n != "" {
				names = append(names, n)
			}
		}
		return names
	}
	for _, n := range p.r2.GetGroupNames() {
		if n != "" && !isDigits(n) {
			names = append(names, n)
		}
	}
	return names
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func (p *Pattern) PassesGates(text string) bool {
	return passGates(p.gates, func(lit gateLiteral) bool { return containsGate(text, lit) })
}

type byteSpan struct{ start, end int }

func (p *Pattern) findAllByte(text string) ([]byteSpan, error) {
	if p.re != nil {
		idx := p.re.FindAllStringIndex(text, -1)
		spans := make([]byteSpan, 0, len(idx))
		for _, m := range idx {
			spans = append(spans, byteSpan{m[0], m[1]})
		}
		return spans, nil
	}
	idx, err := p.r2.FindAllStringIndex(text, -1)
	if err != nil {
		return nil, matchErr(err)
	}
	if idx == nil {
		return nil, nil
	}
	spans := make([]byteSpan, 0, len(idx))
	for _, m := range idx {
		spans = append(spans, byteSpan{m[0], m[1]})
	}
	return spans, nil
}

func (p *Pattern) FindAll(text string) ([]Span, error) {
	bs, err := p.findAllByte(text)
	if err != nil {
		return nil, err
	}
	off := newOffsets(text)
	spans := make([]Span, 0, len(bs))
	for _, b := range bs {
		spans = append(spans, Span{off.toRune(b.start), off.toRune(b.end)})
	}
	return spans, nil
}

type PatternMatch struct {
	p      *Pattern
	text   string
	bstart int
	bend   int
	re     []int
	r2     *regexp2.Match
	off    *offsets
}

func (m *PatternMatch) offsets() *offsets {
	if m.off == nil {
		m.off = newOffsets(m.text)
	}
	return m.off
}

func (m *PatternMatch) Start() int { return m.offsets().toRune(m.bstart) }
func (m *PatternMatch) End() int   { return m.offsets().toRune(m.bend) }
func (m *PatternMatch) Span() Span { return Span{m.Start(), m.End()} }
func (m *PatternMatch) Text() string {
	return m.text[m.bstart:m.bend]
}

func (m *PatternMatch) GroupByName(name string) (string, bool) {
	if m.r2 != nil {
		if g := m.r2.GroupByName(name); g != nil {
			return g.String(), true
		}
		return "", false
	}
	for i, n := range m.p.re.SubexpNames() {
		if i > 0 && n == name {
			return m.groupIndex(i)
		}
	}
	return "", false
}

func (m *PatternMatch) GroupByNumber(num int) (string, bool) {
	if num < 0 {
		return "", false
	}
	if m.r2 != nil {
		if g := m.r2.GroupByNumber(num); g != nil {
			return g.String(), true
		}
		return "", false
	}
	if num*2+1 >= len(m.re) {
		return "", false
	}
	return m.groupIndex(num)
}

func (m *PatternMatch) groupIndex(i int) (string, bool) {
	s, e := m.re[i*2], m.re[i*2+1]
	if s < 0 || e < 0 {
		return "", false
	}
	return m.text[s:e], true
}

func (p *Pattern) Search(text string) (*PatternMatch, error) {
	if p.re != nil {
		idx := p.re.FindStringSubmatchIndex(text)
		if idx == nil {
			return nil, nil
		}
		return &PatternMatch{p: p, text: text, bstart: idx[0], bend: idx[1], re: idx}, nil
	}
	m, err := p.r2.FindStringMatch(text)
	if err != nil || m == nil {
		return nil, matchErr(err)
	}
	off := newOffsets(text)
	return &PatternMatch{p: p, text: text, bstart: off.toByte(m.RuneIndex), bend: off.toByte(m.RuneIndex + m.RuneLength), r2: m, off: off}, nil
}

func (p *Pattern) Match(text string, pos int) (*PatternMatch, error) {
	off := newOffsets(text)
	if pos < 0 || pos > off.runeCount() {
		return nil, nil
	}
	bpos := off.toByte(pos)
	if bpos > len(text) {
		return nil, nil
	}
	if p.re != nil {
		idx := p.re.FindStringSubmatchIndex(text[bpos:])
		if idx == nil {
			return nil, nil
		}
		for i := 1; i < len(idx); i += 2 {
			if idx[i-1] >= 0 {
				idx[i-1] += bpos
				idx[i] += bpos
			}
		}
		return &PatternMatch{p: p, text: text, bstart: idx[0], bend: idx[1], re: idx, off: off}, nil
	}
	m, err := p.r2.FindStringMatchStartingAt(text, bpos)
	if err != nil || m == nil {
		return nil, matchErr(err)
	}
	if m.RuneIndex != pos {
		return nil, nil
	}
	return &PatternMatch{p: p, text: text, bstart: bpos, bend: off.toByte(pos + m.RuneLength), r2: m, off: off}, nil
}
