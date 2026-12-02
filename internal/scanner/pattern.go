package scanner

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2/v2"
)

// See ADR-0052.
const matchTimeout = 5 * time.Second

var errMatchTimeout = errors.New("match timed out")

type Pattern struct {
	Source    string
	expr      string
	gates     gate
	weak      gate
	multiline bool
	re        *regexp.Regexp
	anch      *regexp.Regexp
	anchPrev  *regexp.Regexp
	r2        *regexp2.Regexp
	anch2     *regexp2.Regexp
	anchPrev2 *regexp2.Regexp
	behind    bool
}

func CompilePattern(src string) (*Pattern, error) {
	return compilePattern(src, false)
}

func CompileMultiline(src string) (*Pattern, error) {
	return compilePattern(src, true)
}

func compilePattern(src string, multiline bool) (*Pattern, error) {
	g := literalGates(src)
	weak := g
	if weak == nil {
		weak = literalGatesMin(src, 2)
	}
	re2Src, r2Src := translatePattern(src)
	expr := re2Src
	opts := []regexp2.CompileOption{}
	if multiline {
		expr = "(?m)" + re2Src
		opts = append(opts, regexp2.Multiline)
	}
	ml := multiline || startsMultiline(src)
	re, reErr := regexp.Compile(expr)
	if reErr == nil {
		anch, _ := regexp.Compile(`\A(?:` + expr + `)`)
		anchPrev, _ := regexp.Compile(`\A(?s:.)(?:` + expr + `)`)
		return &Pattern{Source: src, expr: expr, gates: g, weak: weak, multiline: ml, re: re, anch: anch, anchPrev: anchPrev}, nil
	}
	r2, r2Err := regexp2.Compile(r2Src, opts...)
	if r2Err != nil {
		return nil, fmt.Errorf("invalid pattern %q: %v", src, r2Err)
	}
	behind := strings.Contains(r2Src, "(?<=") || strings.Contains(r2Src, "(?<!")
	anchor2 := `\A(?:`
	if behind {
		anchor2 = `\G(?:`
	}
	anch2, _ := regexp2.Compile(anchor2+r2Src+`)`, opts...)
	anchPrev2, _ := regexp2.Compile(`\A(?s:.)(?:`+r2Src+`)`, opts...)
	for _, r := range []*regexp2.Regexp{r2, anch2, anchPrev2} {
		if r != nil {
			r.MatchTimeout = matchTimeout
		}
	}
	return &Pattern{Source: src, expr: expr, gates: g, weak: weak, multiline: ml, r2: r2, anch2: anch2, anchPrev2: anchPrev2, behind: behind}, nil
}

func startsMultiline(src string) bool {
	for strings.HasPrefix(src, "(?") {
		end := strings.IndexByte(src, ')')
		if end < 0 {
			return false
		}
		flags := src[2:end]
		if strings.ContainsAny(flags, ":=") {
			return false
		}
		if on, off, _ := strings.Cut(flags, "-"); strings.ContainsRune(on, 'm') && !strings.ContainsRune(off, 'm') {
			return true
		}
		src = src[end+1:]
	}
	return false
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
	var folded string
	haveFolded := false
	return passGates(p.gates, func(lit gateLiteral) bool {
		if !lit.folded {
			return strings.Contains(text, lit.text)
		}
		if !haveFolded {
			folded = foldText(text)
			haveFolded = true
		}
		return strings.Contains(folded, lit.text)
	})
}

type byteSpan struct{ start, end int }

func (p *Pattern) findAllByte(text string, rt *runeText) ([]byteSpan, error) {
	if p.re != nil {
		idx := p.re.FindAllStringIndex(text, -1)
		spans := make([]byteSpan, 0, len(idx))
		for _, m := range idx {
			spans = append(spans, byteSpan{m[0], m[1]})
		}
		return spans, nil
	}
	var idx [][]int
	var err error
	if rt == nil {
		idx, err = p.r2.FindAllStringIndex(text, -1)
	} else {
		idx, err = p.r2.FindAllRunesIndex(rt.decode(text), -1)
	}
	if err != nil {
		return nil, matchErr(err)
	}
	if idx == nil {
		return nil, nil
	}
	spans := make([]byteSpan, 0, len(idx))
	for _, m := range idx {
		s, e := m[0], m[1]
		if rt != nil {
			s, e = rt.off.toByte(s), rt.off.toByte(e)
		}
		spans = append(spans, byteSpan{s, e})
	}
	return spans, nil
}

func (p *Pattern) findAllFrom(text, folded string, lit gateLiteral, rt *runeText) ([]byteSpan, error) {
	hay := text
	if lit.folded {
		if folded == "" && text != "" {
			return p.findAllByte(text, rt)
		}
		hay = folded
	}
	var spans []byteSpan
	lastEnd := 0
	for off := 0; off < len(hay); {
		i := strings.Index(hay[off:], lit.text)
		if i < 0 {
			break
		}
		start := off + i
		off = start + 1
		if start < lastEnd {
			continue
		}
		if lit.lineStart && start > 0 && !(p.multiline && text[start-1] == '\n') {
			continue
		}
		s, e, ok, err := p.matchAtRunes(text, rt, start)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		spans = append(spans, byteSpan{s, e})
		lastEnd = e
	}
	return spans, nil
}

type runeText struct {
	runes []rune
	off   *offsets
}

func (rt *runeText) decode(text string) []rune {
	if rt.runes == nil {
		rt.runes = make([]rune, utf8.RuneCountInString(text))
		n := 0
		for _, r := range text {
			rt.runes[n] = r
			n++
		}
		rt.off = newOffsets(text)
	}
	return rt.runes
}

func (p *Pattern) matchAtRunes(text string, rt *runeText, bpos int) (int, int, bool, error) {
	if p.re != nil {
		return p.matchAt(text, bpos)
	}
	runes := rt.decode(text)
	ri := rt.off.toRune(bpos)
	var m *regexp2.Match
	var err error
	if p.behind {
		m, err = p.anch2.FindRunesMatchStartingAt(runes, ri)
	} else {
		anch, base := p.anch2, 0
		if ri > 0 {
			anch, base = p.anchPrev2, ri-1
		}
		m, err = anch.FindRunesMatch(runes[base:])
		ri = base
	}
	if err != nil || m == nil {
		return 0, 0, false, matchErr(err)
	}
	return bpos, rt.off.toByte(ri + m.RuneLength), true, nil
}

func prevRuneStart(text string, pos int) int {
	_, size := utf8.DecodeLastRuneInString(text[:pos])
	return pos - size
}

func (p *Pattern) matchAt(text string, start int) (int, int, bool, error) {
	m, err := p.matchAtFull(text, start)
	if err != nil || m == nil {
		return 0, 0, false, matchErr(err)
	}
	return m.bstart, m.bend, true, nil
}

func (p *Pattern) matchAtFull(text string, bpos int) (*PatternMatch, error) {
	if p.re != nil {
		anch, base := p.anch, 0
		if bpos > 0 {
			anch, base = p.anchPrev, prevRuneStart(text, bpos)
		}
		idx := anch.FindStringSubmatchIndex(text[base:])
		if idx == nil {
			return nil, nil
		}
		for i := 1; i < len(idx); i += 2 {
			if idx[i-1] >= 0 {
				idx[i-1] += base
				idx[i] += base
			}
		}
		return &PatternMatch{p: p, text: text, bstart: bpos, bend: idx[1], re: idx}, nil
	}
	if p.behind {
		m, err := p.anch2.FindStringMatchStartingAt(text, bpos)
		if err != nil || m == nil {
			return nil, matchErr(err)
		}
		bend := runeByte(text[bpos:], m.RuneLength) + bpos
		return &PatternMatch{p: p, text: text, bstart: bpos, bend: bend, r2: m}, nil
	}
	anch, base := p.anch2, 0
	if bpos > 0 {
		anch, base = p.anchPrev2, prevRuneStart(text, bpos)
	}
	m, err := anch.FindStringMatch(text[base:])
	if err != nil || m == nil {
		return nil, matchErr(err)
	}
	bend := runeByte(text[base:], m.RuneLength) + base
	return &PatternMatch{p: p, text: text, bstart: bpos, bend: bend, r2: m}, nil
}

func (p *Pattern) FindAll(text string) ([]Span, error) {
	bs, err := p.findAllByte(text, nil)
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
}

func (m *PatternMatch) Start() int { return utf8.RuneCountInString(m.text[:m.bstart]) }
func (m *PatternMatch) End() int {
	return m.Start() + utf8.RuneCountInString(m.text[m.bstart:m.bend])
}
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
	bstart := runeByte(text, m.RuneIndex)
	return &PatternMatch{p: p, text: text, bstart: bstart, bend: runeByte(text[bstart:], m.RuneLength) + bstart, r2: m}, nil
}

func runeByte(text string, runeIndex int) int {
	if runeIndex <= 0 {
		return 0
	}
	if isASCII(text) {
		return min(runeIndex, len(text))
	}
	pos := 0
	for count := 0; count < runeIndex && pos < len(text); count++ {
		_, size := utf8.DecodeRuneInString(text[pos:])
		pos += size
	}
	return pos
}

func (p *Pattern) Match(text string, pos int) (*PatternMatch, error) {
	if pos > utf8.RuneCountInString(text) {
		return nil, nil
	}
	return p.matchAtFull(text, runeByte(text, pos))
}
