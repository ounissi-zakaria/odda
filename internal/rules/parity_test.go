package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/scanner"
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
	byID := make(map[string]flowstore.Record, len(records))
	for _, rec := range records {
		byID[rec.ID] = rec
		h.s.Observe(rec)
	}
	h.s.Flush()
	got := h.findingLines()
	golden := dedupeGolden(t, goldenLines(t), byID)
	if len(got) != len(golden) {
		t.Fatalf("finding count: go %d, python %d\nfirst go-only lines:\n%s", len(got), len(golden), strings.Join(diffLines(got, golden), "\n"))
	}
	for i := range golden {
		var gm, pm map[string]any
		if err := json.Unmarshal([]byte(got[i]), &gm); err != nil {
			t.Fatalf("go line %d: %v", i+1, err)
		}
		if err := json.Unmarshal([]byte(golden[i]), &pm); err != nil {
			t.Fatalf("golden line %d: %v", i+1, err)
		}
		rec := byID[gm["flow_id"].(string)]
		if gm["host"] != rec.Host || gm["path"] != rec.Path {
			t.Fatalf("line %d host/path = %v/%v, want %q/%q", i+1, gm["host"], gm["path"], rec.Host, rec.Path)
		}
		delete(gm, "host")
		delete(gm, "path")
		if !reflect.DeepEqual(gm, pm) {
			t.Fatalf("line %d differs:\n%s", i+1, contextDiff(got, golden, i))
		}
	}
}

func dedupeGolden(t *testing.T, lines []string, byID map[string]flowstore.Record) []string {
	t.Helper()
	type key struct {
		rule, host, sha string
	}
	seen := map[key]bool{}
	var out []string
	for _, line := range lines {
		var f struct {
			RuleID   string             `json:"rule_id"`
			FlowID   string             `json:"flow_id"`
			Evidence []scanner.Evidence `json:"evidence"`
		}
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			t.Fatal(err)
		}
		rec := byID[f.FlowID]
		if scanner.IsBodyOnlyEvidence(f.Evidence) && rec.BodySHA256 != nil && *rec.BodySHA256 != "" {
			k := key{f.RuleID, rec.Host, *rec.BodySHA256}
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, line)
	}
	return out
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
