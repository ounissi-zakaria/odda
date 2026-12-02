package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFixtureParityWithPython(t *testing.T) {
	h := startSession(t)
	doc := loadCorpus(t)
	for _, name := range doc.Slots {
		src, path := fixtureSource(t, name)
		if _, err := h.m.Install(name, src, path, fixtureAssets(t, path), "project", false); err != nil {
			t.Fatalf("install %s: %v", name, err)
		}
	}
	records := materialiseCorpus(t, h.dataDir, doc)
	golden := goldenLines(t)
	for _, rec := range records {
		h.s.Observe(rec)
	}
	deadline := time.Now().Add(settleTimeout)
	var got []string
	for time.Now().Before(deadline) {
		if got = h.findingLines(); len(got) >= len(golden) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	got = h.findingLines()
	if len(got) != len(golden) {
		t.Fatalf("finding count: go %d, python %d\nfirst go-only lines:\n%s", len(got), len(golden), strings.Join(diffLines(got, golden), "\n"))
	}
	for i := range golden {
		if got[i] != golden[i] {
			t.Fatalf("line %d differs:\n%s", i+1, contextDiff(got, golden, i))
		}
	}
}

func contextDiff(got, golden []string, at int) string {
	var b strings.Builder
	lo, hi := max(0, at-2), min(len(got), at+3)
	for i := lo; i < hi; i++ {
		mark := "    "
		if i < len(golden) && got[i] != golden[i] {
			mark = ">>  "
		}
		b.WriteString(mark + tag(got[i]) + "   |   " + tag(golden[i]) + "\n")
	}
	return b.String()
}

func tag(line string) string {
	var f struct {
		RuleID   string `json:"rule_id"`
		FlowID   string `json:"flow_id"`
		Evid     int    `json:"-"`
		Evidence []any  `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(line), &f); err != nil {
		return "?"
	}
	return fmt.Sprintf("%s %s x%d", f.FlowID, f.RuleID, len(f.Evidence))
}

func diffLines(a, b []string) []string {
	seen := map[string]int{}
	for _, line := range b {
		seen[line]++
	}
	var out []string
	for _, line := range a {
		if seen[line] > 0 {
			seen[line]--
			continue
		}
		out = append(out, line)
	}
	for line, n := range seen {
		for range n {
			out = append(out, "python-only: "+line)
		}
	}
	return out
}

func goldenLines(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "parity", "findings.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}
