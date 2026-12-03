package scanner

import (
	"regexp"
	"strings"
)

type idGate interface{}

type idLit int32
type idAll []idGate
type idOne []idGate

var scanHook func(p *Pattern, full bool)

type fastScan struct {
	pats      []*Pattern
	raw       *acDFA
	fold      *acDFA
	gates     []idGate
	weak      []idGate
	prefixes  []gateLiteral
	plans     []anchorPlan
	combined  *regexp.Regexp
	ungatedRE []int
	ungatedR2 []int
}

type gateIndexer struct {
	raw      *acBuilder
	fold     *acBuilder
	foldBase int
}

func (gi *gateIndexer) convert(g gate) idGate {
	switch x := g.(type) {
	case nil:
		return nil
	case litGate:
		lit := gateLiteral(x)
		if lit.folded {
			return idLit(gi.fold.add(lit.text) + int32(gi.foldBase))
		}
		return idLit(gi.raw.add(lit.text))
	case allGate:
		out := make(idAll, 0, len(x))
		for _, child := range x {
			out = append(out, gi.convert(child))
		}
		return out
	case oneGate:
		out := make(idOne, 0, len(x))
		for _, child := range x {
			out = append(out, gi.convert(child))
		}
		return out
	}
	return nil
}

func passIDGates(g idGate, present []bool) bool {
	switch x := g.(type) {
	case nil:
		return true
	case idLit:
		return present[x]
	case idAll:
		for _, child := range x {
			if !passIDGates(child, present) {
				return false
			}
		}
		return true
	case idOne:
		for _, child := range x {
			if passIDGates(child, present) {
				return true
			}
		}
		return false
	}
	return true
}

func newFastScan(pats []*Pattern) *fastScan {
	f := &fastScan{pats: pats}
	if len(pats) == 0 {
		return f
	}
	gi := &gateIndexer{raw: newACBuilder(), fold: newACBuilder()}
	var combined []string
	for i, p := range pats {
		if p.gates == nil {
			if p.re != nil {
				combined = append(combined, p.expr)
				f.ungatedRE = append(f.ungatedRE, i)
			} else {
				f.ungatedR2 = append(f.ungatedR2, i)
			}
			for _, lit := range collectLiterals(p.weak, nil) {
				gi.builder(lit.folded).add(lit.text)
			}
			continue
		}
		for _, lit := range collectLiterals(p.gates, nil) {
			gi.builder(lit.folded).add(lit.text)
		}
	}
	gi.foldBase = len(gi.raw.ids)
	f.gates = make([]idGate, len(pats))
	f.weak = make([]idGate, len(pats))
	f.prefixes = make([]gateLiteral, len(pats))
	f.plans = make([]anchorPlan, len(pats))
	for i, p := range pats {
		if p.gates != nil {
			f.gates[i] = gi.convert(p.gates)
			if _, alternation := p.gates.(oneGate); !alternation {
				f.prefixes[i], _ = prefixLiteral(p.gates)
			}
			if f.prefixes[i].text == "" {
				f.plans[i] = patternAnchorPlan(p)
			}
			continue
		}
		if p.weak == nil {
			continue
		}
		f.weak[i] = gi.convert(p.weak)
	}
	f.raw = gi.raw.build(0)
	if len(gi.fold.ids) > 0 {
		f.fold = gi.fold.build(gi.foldBase)
	}
	if len(combined) > 0 {
		f.combined = regexp.MustCompile("(?:" + strings.Join(combined, ")|(?:") + ")")
	}
	return f
}

func (gi *gateIndexer) builder(folded bool) *acBuilder {
	if folded {
		return gi.fold
	}
	return gi.raw
}

func foldCount(d *acDFA) int {
	if d == nil {
		return 0
	}
	return d.count
}

func (f *fastScan) findAll(text string) ([][]byteSpan, error) {
	results := make([][]byteSpan, len(f.pats))
	if len(f.pats) == 0 {
		return results, nil
	}
	present := make([]bool, f.raw.count+foldCount(f.fold))
	f.raw.scan(text, present)
	var folded string
	if f.fold != nil {
		folded = foldText(text)
		f.fold.scan(folded, present)
	}
	var rt runeText
	ascii := true
	for i := range f.pats {
		if f.plans[i].hasFolded() {
			ascii = isASCII(text)
			break
		}
	}
	run := func(i int) error {
		plan := f.plans[i]
		anchors := plan.anchors
		if !ascii && plan.hasFolded() {
			anchors = plan.raw
			if !plan.rawCover {
				anchors = nil
			}
		}
		if scanHook != nil {
			scanHook(f.pats[i], f.prefixes[i].text == "" && len(anchors) == 0)
		}
		var (
			spans []byteSpan
			err   error
		)
		if f.prefixes[i].text != "" {
			spans, err = f.pats[i].findAllFrom(text, folded, f.prefixes[i], &rt)
		} else if len(anchors) > 0 {
			spans, err = f.pats[i].findAllAnchored(text, folded, anchors, &rt)
		} else {
			spans, err = f.pats[i].findAllByte(text, &rt)
		}
		if err != nil {
			return matchErr(err)
		}
		results[i] = spans
		return nil
	}
	for i := range f.pats {
		if f.gates[i] == nil || !passIDGates(f.gates[i], present) {
			continue
		}
		if err := run(i); err != nil {
			return nil, err
		}
	}
	possible := func(i int) bool { return f.weak[i] == nil || passIDGates(f.weak[i], present) }
	if f.combined != nil && f.anyPossible(f.ungatedRE, possible) && f.combined.FindStringIndex(text) != nil {
		for _, i := range f.ungatedRE {
			if err := run(i); err != nil {
				return nil, err
			}
		}
	}
	for _, i := range f.ungatedR2 {
		if possible(i) {
			if err := run(i); err != nil {
				return nil, err
			}
		}
	}
	return results, nil
}

func (f *fastScan) anyPossible(indices []int, possible func(int) bool) bool {
	for _, i := range indices {
		if possible(i) {
			return true
		}
	}
	return false
}
