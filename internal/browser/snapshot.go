package browser

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyregex"
)

// See ADR-0025, ADR-0026.
const (
	findContextLines = 3
	noBaselineNote   = "(no previous snapshot for this depth — full tree stored as diff baseline)"
	noChanges        = "(no changes since previous snapshot)"
)

var (
	propLine  = regexp.MustCompile(`^\s*- /`)
	boxTag    = regexp.MustCompile(`\s*\[box=[^\]]*\]`)
	refTag    = regexp.MustCompile(`\s*\[ref=[^\]]*\]`)
	deeperTag = regexp.MustCompile(`\s*\[deeper=\d+\]`)
)

func splitlines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '\n':
			lines = append(lines, s[start:i])
			i++
			start = i
		case c == '\r':
			lines = append(lines, s[start:i])
			i++
			if i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
		case c == '\v' || c == '\f' || c == 0x1c || c == 0x1d || c == 0x1e:
			lines = append(lines, s[start:i])
			i++
			start = i
		case c == 0xc2 && i+1 < len(s) && s[i+1] == 0x85:
			lines = append(lines, s[start:i])
			i += 2
			start = i
		case c == 0xe2 && i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xa8 || s[i+2] == 0xa9):
			lines = append(lines, s[start:i])
			i += 3
			start = i
		default:
			i++
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func diffableLines(text string) (raw, keys []string) {
	for _, line := range splitlines(text) {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "[snapshot capped") {
			continue
		}
		key := boxTag.ReplaceAllString(refTag.ReplaceAllString(deeperTag.ReplaceAllString(line, ""), ""), "")
		raw = append(raw, line)
		keys = append(keys, key)
	}
	return raw, keys
}

func ancestorChain(lines []string, idx int) []string {
	chain := []string{}
	indent := len(lines[idx]) - len(strings.TrimLeft(lines[idx], " "))
	for i := idx - 1; i >= 0; i-- {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			continue
		}
		lineIndent := len(line) - len(strings.TrimLeft(line, " "))
		if lineIndent < indent {
			crumb := strings.TrimPrefix(strings.TrimSpace(line), "- ")
			chain = append(chain, strings.TrimRight(crumb, ":"))
			indent = lineIndent
		}
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// See ADR-0026.
type smatch struct{ a, b, size int }

type sopcode struct {
	tag    string
	i1, i2 int
	j1, j2 int
}

type sequenceMatcher struct {
	a, b []string
	b2j  map[string][]int
}

func newSequenceMatcher(a, b []string) *sequenceMatcher {
	m := &sequenceMatcher{a: a, b: b, b2j: map[string][]int{}}
	for i, elt := range b {
		m.b2j[elt] = append(m.b2j[elt], i)
	}
	return m
}

func (m *sequenceMatcher) findLongestMatch(alo, ahi, blo, bhi int) smatch {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		newj2len := make(map[int]int)
		for _, j := range m.b2j[m.a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			newj2len[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = newj2len
	}
	for besti > alo && bestj > blo && m.a[besti-1] == m.b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && m.a[besti+bestsize] == m.b[bestj+bestsize] {
		bestsize++
	}
	return smatch{besti, bestj, bestsize}
}

func (m *sequenceMatcher) matchingBlocks() []smatch {
	la, lb := len(m.a), len(m.b)
	queue := [][4]int{{0, la, 0, lb}}
	blocks := []smatch{}
	for len(queue) > 0 {
		q := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		x := m.findLongestMatch(q[0], q[1], q[2], q[3])
		if x.size == 0 {
			continue
		}
		blocks = append(blocks, x)
		if q[0] < x.a && q[2] < x.b {
			queue = append(queue, [4]int{q[0], x.a, q[2], x.b})
		}
		if x.a+x.size < q[1] && x.b+x.size < q[3] {
			queue = append(queue, [4]int{x.a + x.size, q[1], x.b + x.size, q[3]})
		}
	}
	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].a != blocks[j].a {
			return blocks[i].a < blocks[j].a
		}
		if blocks[i].b != blocks[j].b {
			return blocks[i].b < blocks[j].b
		}
		return blocks[i].size < blocks[j].size
	})
	i1, j1, k1 := 0, 0, 0
	nonAdjacent := []smatch{}
	for _, x := range blocks {
		if i1+k1 == x.a && j1+k1 == x.b {
			k1 += x.size
			continue
		}
		if k1 > 0 {
			nonAdjacent = append(nonAdjacent, smatch{i1, j1, k1})
		}
		i1, j1, k1 = x.a, x.b, x.size
	}
	if k1 > 0 {
		nonAdjacent = append(nonAdjacent, smatch{i1, j1, k1})
	}
	return append(nonAdjacent, smatch{la, lb, 0})
}

func (m *sequenceMatcher) opcodes() []sopcode {
	i, j := 0, 0
	answer := []sopcode{}
	for _, x := range m.matchingBlocks() {
		tag := ""
		if i < x.a && j < x.b {
			tag = "replace"
		} else if i < x.a {
			tag = "delete"
		} else if j < x.b {
			tag = "insert"
		}
		if tag != "" {
			answer = append(answer, sopcode{tag, i, x.a, j, x.b})
		}
		i, j = x.a+x.size, x.b+x.size
		if x.size > 0 {
			answer = append(answer, sopcode{"equal", x.a, i, x.b, j})
		}
	}
	return answer
}

// See ADR-0026.
func renderSnapshotDiff(oldText, newText string) string {
	oldRaw, oldKeys := diffableLines(oldText)
	newRaw, newKeys := diffableLines(newText)
	hunks := [][]string{}
	prevEqual := true
	for _, op := range newSequenceMatcher(oldKeys, newKeys).opcodes() {
		if op.tag == "equal" {
			prevEqual = true
			continue
		}
		lines := []string{}
		for _, ln := range oldRaw[op.i1:op.i2] {
			lines = append(lines, "-"+ln)
		}
		for _, ln := range newRaw[op.j1:op.j2] {
			lines = append(lines, "+"+ln)
		}
		if prevEqual {
			source, idx := newRaw, op.j1
			if op.j2 <= op.j1 {
				source, idx = oldRaw, op.i1
			}
			hunks = append(hunks, append([]string{fmt.Sprintf("[%d] %s", len(hunks)+1, strings.Join(ancestorChain(source, idx), " > "))}, lines...))
		} else {
			hunks[len(hunks)-1] = append(hunks[len(hunks)-1], lines...)
		}
		prevEqual = false
	}
	if len(hunks) == 0 {
		return ""
	}
	out := []string{}
	for _, hunk := range hunks {
		out = append(out, hunk...)
	}
	return strings.Join(out, "\n")
}

func rawIndent(line string) int {
	return len(line) - len(strings.TrimLeft(line, " \t\n\v\f\r"))
}

func contentIndent(line string) (int, bool) {
	if propLine.MatchString(line) || !strings.HasPrefix(strings.TrimLeft(line, " \t\n\v\f\r"), "- ") {
		return 0, false
	}
	return rawIndent(line), true
}

// See ADR-0025.
func MaxContentDepth(lines []string) int {
	deepest := 0
	for _, line := range lines {
		if ind, ok := contentIndent(line); ok && ind/2 > deepest {
			deepest = ind / 2
		}
	}
	return deepest
}

func alignLines(cappedLines, fullLines []string) map[int]int {
	key := func(line string) string {
		return strings.TrimSuffix(boxTag.ReplaceAllString(line, ""), ":")
	}
	match := map[int]int{}
	j := 0
	for i, line := range cappedLines {
		for j < len(fullLines) && key(fullLines[j]) != key(line) {
			j++
		}
		if j >= len(fullLines) {
			return nil
		}
		match[i] = j
		j++
	}
	return match
}

func hiddenLevels(fullLines []string, fullIdx, boundaryIndent int) int {
	deeper := 0
	for _, line := range fullLines[fullIdx+1:] {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t\n\v\f\r"), "- ") || rawIndent(line) <= boundaryIndent {
			break
		}
		if ind, ok := contentIndent(line); ok && ind > boundaryIndent && (ind-boundaryIndent)/2 > deeper {
			deeper = (ind - boundaryIndent) / 2
		}
	}
	return deeper
}

// See ADR-0025.
func AnnotateCappedSnapshot(capped, full string, depth int) string {
	cappedLines := splitlines(capped)
	fullLines := splitlines(full)
	match := alignLines(cappedLines, fullLines)
	if match == nil {
		return capped
	}
	boundaryIndent := depth * 2
	real := depth
	if d := MaxContentDepth(fullLines); d > real {
		real = d
	}
	boundary := map[int]int{}
	var order []int
	for i, line := range cappedLines {
		if ind, ok := contentIndent(line); ok && ind == boundaryIndent {
			if deeper := hiddenLevels(fullLines, match[i], boundaryIndent); deeper > 0 {
				boundary[i] = deeper
				order = append(order, i)
			}
		}
	}
	if len(boundary) == 0 {
		return capped
	}
	tagged := append([]string{}, cappedLines...)
	for _, i := range order {
		line := tagged[i]
		colon := strings.HasSuffix(line, ":")
		if colon {
			line = line[:len(line)-1]
		}
		if colon {
			tagged[i] = fmt.Sprintf("%s [deeper=%d]:", line, boundary[i])
		} else {
			tagged[i] = fmt.Sprintf("%s [deeper=%d]", line, boundary[i])
		}
	}
	hidden := len(fullLines) - len(cappedLines)
	note := fmt.Sprintf("[snapshot capped at depth %d — tree is %d levels deep, %d lines hidden; "+
		"raise depth to see everything, or page_find to search without the full tree]", depth, real, hidden)
	return strings.Join(tagged, "\n") + "\n\n" + note
}

// See ADR-0026, ADR-0052.
func renderFind(text string, pattern *pyregex.Regexp) (string, error) {
	lines := splitlines(text)
	matched := []int{}
	for i, line := range lines {
		ok, err := pattern.MatchString(line)
		if err != nil {
			return "", errs.Param("Regex %s could not finish matching a snapshot line; remove nested quantifiers and backreferences that make it backtrack without bound", pattern)
		}
		if ok {
			matched = append(matched, i)
		}
	}
	if len(matched) == 0 {
		return fmt.Sprintf("No matches for /%s/ in snapshot", pattern.String()), nil
	}
	windows := [][2]int{}
	for _, i := range matched {
		lo, hi := i-findContextLines, i+findContextLines
		if lo < 0 {
			lo = 0
		}
		if hi > len(lines)-1 {
			hi = len(lines) - 1
		}
		if len(windows) > 0 && lo <= windows[len(windows)-1][1]+1 {
			windows[len(windows)-1][1] = hi
		} else {
			windows = append(windows, [2]int{lo, hi})
		}
	}
	blocks := []string{}
	for w, win := range windows {
		first := -1
		for _, i := range matched {
			if win[0] <= i && i <= win[1] {
				first = i
				break
			}
		}
		blocks = append(blocks, fmt.Sprintf("[%d] %s\n%s", w+1, strings.Join(ancestorChain(lines, first), " > "), strings.Join(lines[win[0]:win[1]+1], "\n")))
	}
	return strings.Join(blocks, "\n\n"), nil
}
