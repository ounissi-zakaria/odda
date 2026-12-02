package rules

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

// TestUserCorpusParity runs the real rule corpus (rule.js beside its Python
// twin) over a real captured data dir and holds it to the Python scanner's
// findings (oracle_real.py). Gated: all three env vars must be set.
//
//	ODDA_RULES_CORPUS=~/.config/odda/rules      <slot>/rule.js (+ datasets)
//	ODDA_FLOWS_CORPUS=/path/.odda               read only: its flows are symlinked
//	ODDA_RULES_GOLDEN=/tmp/findings.jsonl       the Python oracle's output
//	ODDA_PARITY_SYNTHETIC=corpus.json           optional crafted flows, appended
//	                                        after the real ones (oracle_real.py format)
//	ODDA_PARITY_SEQUENTIAL=1                    diagnostic: one flow at a time, in index
//	                                        order (the Python scanner's processing order)
func TestUserCorpusParity(t *testing.T) {
	rulesDir := os.Getenv("ODDA_RULES_CORPUS")
	flowsDir := os.Getenv("ODDA_FLOWS_CORPUS")
	goldenPath := os.Getenv("ODDA_RULES_GOLDEN")
	syntheticPath := os.Getenv("ODDA_PARITY_SYNTHETIC")
	if rulesDir == "" || flowsDir == "" || goldenPath == "" {
		t.Skip("set ODDA_RULES_CORPUS, ODDA_FLOWS_CORPUS and ODDA_RULES_GOLDEN to run the corpus parity gate")
	}
	rulesDir, flowsDir, goldenPath = expand(t, rulesDir), expand(t, flowsDir), expand(t, goldenPath)

	var records []flowstore.Record
	h := startSession(t, func(dir, _ string) {
		records = stageFlows(t, dir, flowsDir, goldenPath)
		if syntheticPath != "" {
			records = appendSynthetic(t, dir, records, syntheticPath, goldenPath)
		}
	})
	slotOf := map[string]string{}
	slots := listRuleSlots(t, rulesDir)
	for _, name := range slots {
		path := filepath.Join(rulesDir, name, "rule.js")
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		res, err := h.m.Install(name, string(src), path, "global", false)
		if err != nil {
			t.Fatalf("install %s: %v", name, err)
		}
		for _, id := range res["rules"].([]string) {
			slotOf[id] = name
		}
	}
	for _, f := range h.bootFailures {
		t.Errorf("boot failure: %s", f)
	}

	// ODDA_PARITY_SEQUENTIAL=1 hands the scanner one flow at a time — the
	// Python scanner's processing order — to separate rule-translation diffs
	// from the order-dependent stateful rules' behaviour under scan concurrency.
	if os.Getenv("ODDA_PARITY_SEQUENTIAL") != "" {
		for _, rec := range records {
			h.s.Observe(rec)
			h.s.Flush()
		}
	} else {
		for _, rec := range records {
			h.s.Observe(rec)
		}
	}
	golden := readFindings(t, goldenPath)
	deadline := time.Now().Add(settleTimeout)
	var got []string
	for time.Now().Before(deadline) {
		h.s.Flush()
		if got = readFindings(t, filepath.Join(h.dataDir, "scanner", "findings.jsonl")); len(got) >= len(golden) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	h.s.Flush()
	got = readFindings(t, filepath.Join(h.dataDir, "scanner", "findings.jsonl"))
	compareFindings(t, got, golden, slotOf, slots)
}

func expand(t *testing.T, p string) string {
	t.Helper()
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

// stageFlows mirrors the real flows into the session's data dir without
// exposing the real dir to any write: `flows/` is a real directory holding a
// symlink per real flow directory (read-only use — nothing writes into a flow
// dir) and a plain COPY of the index, never a symlink of `flows/` or of
// `flows.jsonl`. The records to observe are the index the Python oracle pinned
// beside its golden when there is one (the live index can grow between the two
// runs), else the index as it stands now.
func stageFlows(t *testing.T, dataDir, flowsDir, goldenPath string) []flowstore.Record {
	t.Helper()
	realFlows := filepath.Join(flowsDir, "flows")
	dst := filepath.Join(dataDir, "flows")
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(realFlows)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "flows.jsonl" {
			continue
		}
		if err := os.Symlink(filepath.Join(realFlows, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	pinned := goldenPath + ".flows.jsonl"
	if _, err := os.Stat(pinned); err != nil {
		pinned = filepath.Join(realFlows, "flows.jsonl")
	}
	records := readIndex(t, pinned)
	var index bytes.Buffer
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		index.Write(line)
		index.WriteByte('\n')
	}
	// A regular file, not a symlink: rule.js cross-flow reads (flows/flows.jsonl)
	// and the synthetic flows below land only in the temp dir.
	if err := os.WriteFile(filepath.Join(dst, "flows.jsonl"), index.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return records
}

// appendSynthetic materialises the crafted corpus after the real flows.
func appendSynthetic(t *testing.T, dataDir string, records []flowstore.Record, syntheticPath, goldenPath string) []flowstore.Record {
	t.Helper()
	var doc corpusDoc
	raw, err := os.ReadFile(expand(t, syntheticPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", syntheticPath, err)
	}
	materialised := materialiseCorpus(t, dataDir, doc)
	// The pinned index already lists the synthetic flows when the oracle ran
	// with them; its records are authoritative, the materialisation is for files.
	if _, err := os.Stat(goldenPath + ".flows.jsonl"); err == nil {
		return records
	}
	return append(records, materialised...)
}

func listRuleSlots(t *testing.T, rulesDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(rulesDir)
	if err != nil {
		t.Fatal(err)
	}
	var slots []string
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(rulesDir, e.Name(), RuleFilename)); err == nil {
				slots = append(slots, e.Name())
			}
		}
	}
	sort.Strings(slots)
	return slots
}

func readIndex(t *testing.T, path string) []flowstore.Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var records []flowstore.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var rec flowstore.Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		records = append(records, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

// readFindings returns each finding normalised: parsed, per-run ids and
// timestamps dropped, keys sorted.
func readFindings(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, key := range []string{"id", "ts", "timestamp", "created_at", "time"} {
			delete(m, key)
		}
		canonical, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(canonical))
	}
	return out
}

func ruleID(line string) string {
	var f struct {
		RuleID string `json:"rule_id"`
	}
	if err := json.Unmarshal([]byte(line), &f); err != nil {
		return "?"
	}
	return f.RuleID
}

// compareFindings asserts the multisets are identical and reports per-slot
// counts, the rules that never fired, and the differing pairs.
func compareFindings(t *testing.T, got, golden []string, slotOf map[string]string, slots []string) {
	t.Helper()
	count := func(lines []string) map[string]int {
		m := map[string]int{}
		for _, line := range lines {
			m[line]++
		}
		return m
	}
	_ = count
	perRule := func(lines []string) map[string]int {
		m := map[string]int{}
		for _, line := range lines {
			m[ruleID(line)]++
		}
		return m
	}
	pyRules, goRules := perRule(golden), perRule(got)
	var b strings.Builder
	fmt.Fprintf(&b, "findings: python %d, go %d\n", len(golden), len(got))
	slotPy, slotGo := map[string]int{}, map[string]int{}
	cold := []string{}
	for id := range pyRules {
		slot := slotOf[id]
		if slot == "" {
			slot = "(python only)"
		}
		slotPy[slot] += pyRules[id]
		slotGo[slot] += goRules[id]
		if pyRules[id] == 0 {
			cold = append(cold, id)
		}
	}
	for id, n := range goRules {
		if _, seen := pyRules[id]; !seen {
			slotGo[slotOf[id]] += n
		}
	}
	for _, slot := range slots {
		mark := "ok"
		if slotPy[slot] != slotGo[slot] {
			mark = "MISMATCH"
		}
		fmt.Fprintf(&b, "  %-22s python %5d  go %5d  %s\n", slot, slotPy[slot], slotGo[slot], mark)
	}
	t.Log(b.String())

	var goOnly, pyOnly []string
	seen := map[string]int{}
	for _, line := range got {
		seen[line]++
	}
	for _, line := range golden {
		if seen[line] > 0 {
			seen[line]--
			continue
		}
		pyOnly = append(pyOnly, line)
	}
	pySeen := map[string]int{}
	for _, line := range golden {
		pySeen[line]++
	}
	for _, line := range got {
		if pySeen[line] > 0 {
			pySeen[line]--
			continue
		}
		goOnly = append(goOnly, line)
	}
	if len(cold) > 0 {
		sort.Strings(cold)
		t.Logf("rules with no finding on this corpus (%d): %s", len(cold), strings.Join(cold, ", "))
	}
	if len(goOnly) == 0 && len(pyOnly) == 0 {
		return
	}
	const show = 20
	var d strings.Builder
	fmt.Fprintf(&d, "findings differ: go-only %d, python-only %d\n", len(goOnly), len(pyOnly))
	for i, line := range goOnly {
		if i == show {
			d.WriteString("…\n")
			break
		}
		d.WriteString("go-only:     " + line + "\n")
	}
	for i, line := range pyOnly {
		if i == show {
			d.WriteString("…\n")
			break
		}
		d.WriteString("python-only: " + line + "\n")
	}
	t.Error(d.String())
}
