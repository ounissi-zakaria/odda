package scanner

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// See ADR-0052.
const gateMinLiteral = 3

type gateLiteral struct {
	text      string
	folded    bool
	prefix    bool
	lineStart bool
}

type gate interface{ isGate() }

type litGate gateLiteral
type allGate []gate
type oneGate []gate

func (litGate) isGate() {}
func (allGate) isGate() {}
func (oneGate) isGate() {}

func passGates(g gate, present func(gateLiteral) bool) bool {
	switch x := g.(type) {
	case nil:
		return true
	case litGate:
		return present(gateLiteral(x))
	case allGate:
		for _, child := range x {
			if !passGates(child, present) {
				return false
			}
		}
		return true
	case oneGate:
		for _, child := range x {
			if passGates(child, present) {
				return true
			}
		}
		return false
	}
	return true
}

func collectLiterals(g gate, out []gateLiteral) []gateLiteral {
	switch x := g.(type) {
	case litGate:
		out = append(out, gateLiteral(x))
	case allGate:
		for _, child := range x {
			out = collectLiterals(child, out)
		}
	case oneGate:
		for _, child := range x {
			out = collectLiterals(child, out)
		}
	}
	return out
}

func literalGates(src string) gate {
	return literalGatesMin(src, gateMinLiteral)
}

func literalGatesMin(src string, minLit int) gate {
	p := &gateParser{s: src, atStart: true, minLit: minLit}
	g := p.alternation()
	if g == nil || len(collectLiterals(g, nil)) == 0 {
		return nil
	}
	return g
}

type gateParser struct {
	s       string
	i       int
	ci      bool
	x       bool
	atStart bool
	minLit  int
}

func prefixLiteral(g gate) (gateLiteral, bool) {
	switch x := g.(type) {
	case litGate:
		if x.prefix {
			return gateLiteral(x), true
		}
	case allGate:
		return prefixLiteral(x[0])
	}
	return gateLiteral{}, false
}

type concatState struct {
	run       []rune
	runCI     bool
	children  []gate
	atStart   bool
	lineStart bool
	minLit    int
}

func (cs *concatState) flush() {
	if len(cs.run) >= cs.minLit {
		lit := string(cs.run)
		if cs.runCI {
			if !isASCII(lit) {
				cs.run = cs.run[:0]
				return
			}
			lit = foldText(lit)
		}
		cs.children = append(cs.children, litGate{text: lit, folded: cs.runCI, prefix: cs.atStart, lineStart: cs.atStart && cs.lineStart})
	}
	cs.run = cs.run[:0]
}

const (
	atomLiteral = iota
	atomOther
)

func (p *gateParser) alternation() gate {
	var alts []gate
	for {
		alt := p.concat()
		if all, ok := alt.(allGate); ok && len(all) == 1 {
			alt = all[0]
		}
		alts = append(alts, alt)
		if p.i >= len(p.s) || p.s[p.i] != '|' {
			break
		}
		p.i++
	}
	if len(alts) == 1 {
		return alts[0]
	}
	for _, alt := range alts {
		if alt == nil {
			return nil
		}
	}
	return oneGate(alts)
}

func (p *gateParser) concat() gate {
	cs := &concatState{run: make([]rune, 0, 16), atStart: p.atStart, minLit: p.minLit}
	p.atStart = false
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '|' || c == ')' {
			break
		}
		switch c {
		case '(':
			if strings.HasPrefix(p.s[p.i:], "(?#") {
				p.skipComment()
				continue
			}
			if p.flagGroup() {
				cs.flush()
				continue
			}
			cs.flush()
			cs.atStart = false
			ci, x := p.ci, p.x
			g := p.group()
			p.ci, p.x = ci, x
			if min := p.quantifier(); min != 0 && g != nil {
				cs.children = append(cs.children, g)
			}
		case '[':
			cs.flush()
			cs.atStart = false
			p.class()
			p.quantifier()
		case '^':
			cs.flush()
			if cs.atStart {
				cs.lineStart = true
			}
			p.i++
		case '.', '$':
			cs.flush()
			cs.atStart = false
			p.i++
			p.quantifier()
		case '\\':
			r, kind := p.escape()
			if kind == atomLiteral {
				if p.quantifier() >= 0 {
					cs.flush()
					cs.atStart = false
				} else {
					cs.run = append(cs.run, r)
					cs.runCI = p.ci
				}
			} else {
				cs.flush()
				cs.atStart = false
				p.quantifier()
			}
		case '*', '+', '?':
			p.i++
			p.quantifierSuffix()
			cs.flush()
			cs.atStart = false
		case '{':
			if p.quantifier() >= 0 {
				cs.flush()
				cs.atStart = false
				continue
			}
			p.plain(cs)
		default:
			p.plain(cs)
		}
	}
	cs.flush()
	if len(cs.children) == 0 {
		return nil
	}
	return allGate(cs.children)
}

func (p *gateParser) plain(cs *concatState) {
	r, size := utf8.DecodeRuneInString(p.s[p.i:])
	if p.x {
		if r == '#' {
			for p.i < len(p.s) && p.s[p.i] != '\n' {
				p.i++
			}
			return
		}
		if isSpaceRune(r) {
			p.i += size
			return
		}
	}
	p.i += size
	if p.quantifier() >= 0 {
		cs.flush()
		cs.atStart = false
		return
	}
	cs.run = append(cs.run, r)
	cs.runCI = p.ci
}

func (p *gateParser) flagGroup() bool {
	if !strings.HasPrefix(p.s[p.i:], "(?") {
		return false
	}
	j := p.i + 2
	for j < len(p.s) && strings.ContainsRune("imsxu-", rune(p.s[j])) {
		j++
	}
	if j >= len(p.s) || p.s[j] != ')' || j == p.i+2 {
		return false
	}
	p.applyFlags(p.s[p.i+2 : j])
	p.i = j + 1
	return true
}

func (p *gateParser) quantifierSuffix() {
	if p.i < len(p.s) && (p.s[p.i] == '?' || p.s[p.i] == '+') {
		p.i++
	}
}

func (p *gateParser) quantifier() int {
	if p.i >= len(p.s) {
		return -1
	}
	min := 0
	switch p.s[p.i] {
	case '*':
		p.i++
	case '+':
		p.i++
		min = 1
	case '?':
		p.i++
	case '{':
		next, lo, ok := p.braces()
		if !ok {
			return -1
		}
		p.i = next
		min = lo
	default:
		return -1
	}
	p.quantifierSuffix()
	return min
}

func (p *gateParser) braces() (next, min int, ok bool) {
	j := p.i + 1
	lo, digits := 0, 0
	for j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' {
		lo = lo*10 + int(p.s[j]-'0')
		j++
		digits++
	}
	if j < len(p.s) && p.s[j] == '}' {
		if digits == 0 {
			return 0, 0, false
		}
		return j + 1, lo, true
	}
	if j >= len(p.s) || p.s[j] != ',' {
		return 0, 0, false
	}
	j++
	for j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' {
		j++
	}
	if j >= len(p.s) || p.s[j] != '}' {
		return 0, 0, false
	}
	return j + 1, lo, true
}

func (p *gateParser) group() gate {
	rest := p.s[p.i:]
	switch {
	case strings.HasPrefix(rest, "(?="), strings.HasPrefix(rest, "(?!"),
		strings.HasPrefix(rest, "(?<="), strings.HasPrefix(rest, "(?<!"),
		strings.HasPrefix(rest, "(?P="), strings.HasPrefix(rest, "(?("):
		p.skipBalanced()
		return nil
	case strings.HasPrefix(rest, "(?P<"), strings.HasPrefix(rest, "(?<"):
		end := strings.IndexByte(rest, '>')
		if end < 0 {
			p.i = len(p.s)
			return nil
		}
		p.i += end + 1
	case strings.HasPrefix(rest, "(?'"):
		end := strings.IndexByte(rest[3:], '\'')
		if end < 0 {
			p.i = len(p.s)
			return nil
		}
		p.i += 3 + end + 1
	case strings.HasPrefix(rest, "(?:"), strings.HasPrefix(rest, "(?>"):
		p.i += 3
	case strings.HasPrefix(rest, "(?"):
		j := p.i + 2
		for j < len(p.s) && strings.ContainsRune("imsxu-", rune(p.s[j])) {
			j++
		}
		if j >= len(p.s) || p.s[j] != ':' {
			p.skipBalanced()
			return nil
		}
		p.applyFlags(p.s[p.i+2 : j])
		p.i = j + 1
	default:
		p.i++
	}
	g := p.alternation()
	if p.i < len(p.s) && p.s[p.i] == ')' {
		p.i++
	}
	if all, ok := g.(allGate); ok && len(all) == 1 {
		return all[0]
	}
	return g
}

func (p *gateParser) applyFlags(flags string) {
	off := false
	for _, c := range flags {
		switch c {
		case '-':
			off = true
		case 'i':
			p.ci = !off
		case 'x':
			p.x = !off
		}
	}
}

func (p *gateParser) skipComment() {
	for p.i < len(p.s) && p.s[p.i] != ')' {
		p.i++
	}
	p.i++
}

func (p *gateParser) skipBalanced() {
	depth := 0
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch c {
		case '\\':
			p.i++
		case '[':
			p.class()
			continue
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				p.i++
				return
			}
		}
		p.i++
	}
}

func (p *gateParser) class() {
	p.i++
	if p.i < len(p.s) && p.s[p.i] == '^' {
		p.i++
	}
	if p.i < len(p.s) && p.s[p.i] == ']' {
		p.i++
	}
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ']':
			p.i++
			return
		case '\\':
			p.i++
			if p.i < len(p.s) {
				p.i++
			}
		case '[':
			if strings.HasPrefix(p.s[p.i:], "[:") {
				if end := strings.Index(p.s[p.i:], ":]"); end >= 0 {
					p.i += end + 2
					continue
				}
			}
			p.i++
		default:
			p.i++
		}
	}
}

func (p *gateParser) escape() (rune, int) {
	p.i++
	if p.i >= len(p.s) {
		return 0, atomOther
	}
	c := p.s[p.i]
	switch {
	case c == 'x' || c == 'u' || c == 'U':
		p.i++
		return p.hexEscape(c)
	case c == '0':
		v := 0
		for n := 0; n < 3 && p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '7'; n++ {
			v = v*8 + int(p.s[p.i]-'0')
			p.i++
		}
		return rune(v), atomLiteral
	case c >= '1' && c <= '9':
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
		return 0, atomOther
	case c == 'p' || c == 'P':
		p.i++
		if p.i < len(p.s) && p.s[p.i] == '{' {
			if end := strings.IndexByte(p.s[p.i:], '}'); end >= 0 {
				p.i += end + 1
				return 0, atomOther
			}
		}
		if p.i < len(p.s) {
			p.i++
		}
		return 0, atomOther
	case c == 'k' || c == 'g':
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '<' || p.s[p.i] == '{' || p.s[p.i] == '\'') {
			closing := map[byte]byte{'<': '>', '{': '}', '\'': '\''}[p.s[p.i]]
			if end := strings.IndexByte(p.s[p.i:], closing); end >= 0 {
				p.i += end + 1
				return 0, atomOther
			}
		}
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
		return 0, atomOther
	case c == 'Q':
		p.i++
		if end := strings.Index(p.s[p.i:], `\E`); end >= 0 {
			p.i += end + 2
		} else {
			p.i = len(p.s)
		}
		return 0, atomOther
	}
	p.i++
	switch c {
	case 'n':
		return '\n', atomLiteral
	case 'r':
		return '\r', atomLiteral
	case 't':
		return '\t', atomLiteral
	case 'f':
		return '\f', atomLiteral
	case 'v':
		return '\v', atomLiteral
	case 'a':
		return 7, atomLiteral
	}
	r, size := utf8.DecodeRuneInString(p.s[p.i-1:])
	if r == utf8.RuneError && size <= 1 {
		return 0, atomOther
	}
	if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
		return 0, atomOther
	}
	return r, atomLiteral
}

func (p *gateParser) hexEscape(kind byte) (rune, int) {
	if p.i < len(p.s) && p.s[p.i] == '{' {
		end := strings.IndexByte(p.s[p.i:], '}')
		if end < 0 {
			return 0, atomOther
		}
		v, ok := parseHex(p.s[p.i+1 : p.i+end])
		if !ok {
			return 0, atomOther
		}
		p.i += end + 1
		return v, atomLiteral
	}
	width := map[byte]int{'x': 2, 'u': 4, 'U': 8}[kind]
	if p.i+width > len(p.s) {
		return 0, atomOther
	}
	v, ok := parseHex(p.s[p.i : p.i+width])
	if !ok {
		return 0, atomOther
	}
	p.i += width
	return v, atomLiteral
}

func parseHex(s string) (rune, bool) {
	var v rune
	for i := 0; i < len(s); i++ {
		d := hexDigit(s[i])
		if d < 0 {
			return 0, false
		}
		v = v*16 + rune(d)
	}
	return v, true
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func isSpaceRune(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	}
	return false
}

func orbitMin(r rune) rune {
	m, x := r, r
	for {
		x = unicode.SimpleFold(x)
		if x < utf8.RuneSelf {
			return unicode.ToLower(x)
		}
		if x < m {
			m = x
		}
		if x == r {
			return m
		}
	}
}

func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}
	m := orbitMin(r)
	for _, x := range []rune{unicode.ToLower(r), unicode.ToUpper(r)} {
		if v := orbitMin(x); v < m {
			m = v
		}
	}
	return m
}
