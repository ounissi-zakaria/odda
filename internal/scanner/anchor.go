package scanner

import (
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"
)

// See ADR-0052.

type anchorPlan struct {
	anchors  []scanAnchor
	raw      []scanAnchor
	rawCover bool
}

func (p anchorPlan) hasFolded() bool {
	return len(p.anchors) != len(p.raw)
}

func patternAnchorPlan(p *Pattern) anchorPlan {
	var plan anchorPlan
	plan.anchors = patternAnchors(p)
	have := make(map[string]bool)
	for _, anchor := range plan.anchors {
		if anchor.lit.folded {
			continue
		}
		plan.raw = append(plan.raw, anchor)
		have[anchor.lit.text] = true
	}
	plan.rawCover = gateCovered(p.gates, func(text string) bool { return have[text] })
	return plan
}

type scanAnchor struct {
	lit       gateLiteral
	maxPrefix int
}

func patternAnchors(p *Pattern) []scanAnchor {
	re, err := syntax.Parse(p.expr, syntax.Perl)
	if err != nil {
		return nil
	}
	literals := make(map[string]gateLiteral)
	for _, lit := range collectLiterals(p.gates, nil) {
		if old, ok := literals[lit.text]; !ok || old.folded && !lit.folded {
			literals[lit.text] = lit
		}
	}
	var anchors []scanAnchor
	var walk func(*syntax.Regexp, int)
	walk = func(node *syntax.Regexp, prefix int) {
		if node.Op == syntax.OpLiteral {
			folded := node.Flags&syntax.FoldCase != 0
			text := string(node.Rune)
			if folded {
				if !isASCII(text) {
					return
				}
				text = foldText(text)
			}
			if prefix >= 0 {
				for litText, lit := range literals {
					if folded && !lit.folded {
						continue
					}
					for off := 0; off < len(text); {
						index := strings.Index(text[off:], litText)
						if index < 0 {
							break
						}
						start := off + index
						anchors = append(anchors, scanAnchor{
							lit:       lit,
							maxPrefix: (prefix + utf8.RuneCountInString(text[:start])) * utf8.UTFMax,
						})
						off = start + 1
					}
				}
			}
			return
		}
		switch node.Op {
		case syntax.OpCapture:
			walk(node.Sub[0], prefix)
		case syntax.OpConcat:
			for _, child := range node.Sub {
				walk(child, prefix)
				if prefix < 0 {
					continue
				}
				n := maxRegexpRunes(child)
				if n < 0 {
					prefix = -1
				} else {
					prefix += n
				}
			}
		case syntax.OpAlternate:
			for _, child := range node.Sub {
				walk(child, prefix)
			}
		case syntax.OpPlus:
			walk(node.Sub[0], prefix)
		case syntax.OpRepeat:
			if node.Min > 0 {
				walk(node.Sub[0], prefix)
			}
		}
	}
	walk(re, 0)
	have := make(map[string]bool, len(anchors))
	for _, anchor := range anchors {
		have[anchor.lit.text] = true
	}
	if !gateCovered(p.gates, func(text string) bool { return have[text] }) {
		return nil
	}
	return anchors
}

func gateCovered(g gate, have func(string) bool) bool {
	switch x := g.(type) {
	case litGate:
		return have(gateLiteral(x).text)
	case allGate:
		for _, child := range x {
			if gateCovered(child, have) {
				return true
			}
		}
		return false
	case oneGate:
		for _, child := range x {
			if !gateCovered(child, have) {
				return false
			}
		}
		return true
	}
	return false
}

func maxRegexpRunes(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpNoMatch:
		return -1
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return 0
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return 1
	case syntax.OpCapture:
		return maxRegexpRunes(re.Sub[0])
	case syntax.OpQuest:
		return maxRegexpRunes(re.Sub[0])
	case syntax.OpPlus, syntax.OpStar:
		if maxRegexpRunes(re.Sub[0]) == 0 {
			return 0
		}
		return -1
	case syntax.OpRepeat:
		child := maxRegexpRunes(re.Sub[0])
		if child < 0 {
			return -1
		}
		if re.Max < 0 {
			if child == 0 {
				return 0
			}
			return -1
		}
		return child * re.Max
	case syntax.OpConcat:
		total := 0
		for _, child := range re.Sub {
			n := maxRegexpRunes(child)
			if n < 0 {
				return -1
			}
			total += n
		}
		return total
	case syntax.OpAlternate:
		total := -1
		for _, child := range re.Sub {
			if n := maxRegexpRunes(child); n > total {
				total = n
			}
		}
		return total
	}
	return -1
}

func (p *Pattern) findAllAnchored(text, folded string, anchors []scanAnchor, rt *runeText) ([]byteSpan, error) {
	var candidates []byteSpan
	for _, anchor := range anchors {
		hay := text
		if anchor.lit.folded {
			hay = folded
		}
		for off := 0; off < len(hay); {
			index := strings.Index(hay[off:], anchor.lit.text)
			if index < 0 {
				break
			}
			pos := off + index
			off = pos + 1
			if anchor.lit.lineStart && pos > 0 && !(p.multiline && text[pos-1] == '\n') {
				continue
			}
			start := max(0, pos-anchor.maxPrefix)
			for start < pos && !utf8.RuneStart(text[start]) {
				start++
			}
			for start <= pos {
				s, e, ok, err := p.matchAtRunes(text, rt, start)
				if err != nil {
					return nil, err
				}
				if ok && s <= pos && e >= pos+len(anchor.lit.text) {
					candidates = append(candidates, byteSpan{s, e})
				}
				if start == pos {
					break
				}
				_, size := utf8.DecodeRuneInString(text[start:])
				start += size
			}
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	slices.SortFunc(candidates, func(a, b byteSpan) int {
		if a.start < b.start {
			return -1
		}
		if a.start > b.start {
			return 1
		}
		if a.end < b.end {
			return -1
		}
		if a.end > b.end {
			return 1
		}
		return 0
	})
	spans := make([]byteSpan, 0, len(candidates))
	lastEnd := 0
	for _, candidate := range candidates {
		if candidate.start < lastEnd {
			continue
		}
		if len(spans) > 0 {
			last := spans[len(spans)-1]
			if last == candidate {
				continue
			}
		}
		spans = append(spans, candidate)
		lastEnd = candidate.end
	}
	return spans, nil
}
