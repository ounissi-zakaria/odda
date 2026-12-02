package e2e

// See ADR-0043.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/scanner"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

const (
	t14Marker      = "t14-memo"
	memoMaxEntries = 1024
	memoBudgetByte = 8 * 1024 * 1024
)

func memoRegister(t *testing.T, s *scanner.Scanner, rules ...*scanner.Rule) {
	t.Helper()
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateBodyBurstDrainsInSmallFractionOfUniqueTime(t *testing.T) {
	t.Parallel()
	var residual []string
	for _, literal := range []string{
		"'payload", "function", "return", "var", "t14", "abcdefghijklmnopqrstuvwxyz",
		"0123456789", "payload-abc", "function f", "return a", "var a", "f(){return",
	} {
		residual = append(residual, "("+literal+`)-\1`)
	}
	rules := []*scanner.Rule{
		{ID: "t14.burst", Severity: scanner.Low, Title: "Burst marker", Body: []string{
			t14Marker + "=[0-9]+", "never-there-literal-one", "absent-literal-two", `window\._nothing`, `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}`,
		}},
		{ID: "t14.burst-residual", Severity: scanner.Info, Title: "Burst residual", Body: residual},
	}
	line := "var t14 = 'payload-abcdefghijklmnopqrstuvwxyz-0123456789';\n"
	filler := strings.Repeat(line, 1*1024*1024/len(line))
	const burstFlows = 48
	burst := func(markerValue int, nonce *int) []byte {
		tail := ""
		if nonce != nil {
			tail = fmt.Sprintf("// nonce %d\n", *nonce)
		}
		return []byte(fmt.Sprintf("%s=%d\n%s%s", t14Marker, markerValue, filler, tail))
	}
	drainElapsed := func(bodies [][]byte) (time.Duration, int, int) {
		dataDir := filepath.Join(t.TempDir(), ".odda")
		flows := make([]flowstore.Record, 0, len(bodies))
		for i, body := range bodies {
			flows = append(flows, storedFlow(t, dataDir, fmt.Sprintf("%05d", i), body, storedFlowOpts{query: "t14param=yes"}))
		}
		s := scanner.New(dataDir)
		memoRegister(t, s, rules...)
		index, elapsed := drainFindings(t, s, dataDir, flows, len(flows), 300*time.Second)
		entries, _ := s.MemoStats()
		return elapsed, len(index), entries
	}
	unique := make([][]byte, 0, burstFlows)
	for i := range burstFlows {
		unique = append(unique, burst(1000+i, &i))
	}
	uniqueElapsed, uniqueFindings, uniqueEntries := drainElapsed(unique)
	dup := make([][]byte, burstFlows)
	for i := range dup {
		dup[i] = burst(7, nil)
	}
	dupElapsed, dupFindings, dupEntries := drainElapsed(dup)

	if uniqueFindings != burstFlows || dupFindings != burstFlows {
		t.Fatalf("findings unique=%d dup=%d", uniqueFindings, dupFindings)
	}
	if uniqueEntries != burstFlows || dupEntries != 1 {
		t.Fatalf("memo entries unique=%d dup=%d: the duplicate burst must scan one body once", uniqueEntries, dupEntries)
	}
	if uniqueElapsed <= 400*time.Millisecond {
		t.Fatalf("unique burst too fast to compare: %s", uniqueElapsed)
	}
	if dupElapsed*3 >= uniqueElapsed {
		t.Fatalf("duplicate burst %s not a small fraction of unique %s", dupElapsed, uniqueElapsed)
	}
}

func TestBodyMemoStaysBoundedUnderPressure(t *testing.T) {
	t.Parallel()
	rule := &scanner.Rule{ID: "t14.pressure", Severity: scanner.Low, Title: "Pressure marker", Body: []string{t14Marker + "-[0-9]+"}}
	dataDir := filepath.Join(t.TempDir(), ".odda")
	var bodies [][]byte
	for i := range 60 {
		bodies = append(bodies, []byte(strings.Repeat(t14Marker+"-7\n", 2500)+fmt.Sprintf("// nonce %d\n", i)))
	}
	for i := range 1100 {
		bodies = append(bodies, []byte(fmt.Sprintf("%s-%d\n", t14Marker, 1000+i)))
	}
	var records []flowstore.Record
	for i, body := range bodies {
		records = append(records, storedFlow(t, dataDir, fmt.Sprintf("%05d", i), body, storedFlowOpts{query: "t14param=yes"}))
	}
	s := scanner.New(dataDir)
	memoRegister(t, s, rule)
	index, _ := drainFindings(t, s, dataDir, records, len(records), 120*time.Second)
	entries, bytes := s.MemoStats()
	if len(index) != len(records) {
		t.Fatalf("findings %d, records %d", len(index), len(records))
	}
	if entries > memoMaxEntries || bytes > memoBudgetByte {
		t.Fatalf("memo entries=%d bytes=%d", entries, bytes)
	}
	if entries >= len(records) {
		t.Fatalf("no eviction under pressure: %d entries", entries)
	}
}

func TestDuplicateBodyFlowsEachRecordTheirOwnFindings(t *testing.T) {
	t.Parallel()
	rules := []*scanner.Rule{
		{ID: "t14.body", Severity: scanner.Low, Title: "Memo body marker", Body: []string{t14Marker + "-[0-9]+"}},
		{ID: "t14.header", Severity: scanner.Info, Title: "Memo header marker", Headers: []string{"X-T14-Hit"}},
		{ID: "t14.query", Severity: scanner.Info, Title: "Memo query marker", RequestQuery: []string{"t14param"}},
	}
	dataDir := filepath.Join(t.TempDir(), ".odda")
	body := []byte("leading text\n" + t14Marker + "-7 trailing text\n")
	var records []flowstore.Record
	for _, id := range []string{"00001", "00002"} {
		records = append(records, storedFlow(t, dataDir, id, body, storedFlowOpts{query: "t14param=yes"}))
	}
	s := scanner.New(dataDir)
	memoRegister(t, s, rules...)
	index, _ := drainFindings(t, s, dataDir, records, 6, 120*time.Second)

	byFlowRule := map[string]map[string]any{}
	for _, rec := range index {
		byFlowRule[asStr(rec["flow_id"])+"/"+asStr(rec["rule_id"])] = rec
	}
	if len(byFlowRule) != 6 {
		t.Fatalf("pairs %v", byFlowRule)
	}
	for _, ruleID := range []string{"t14.body", "t14.header", "t14.query"} {
		first, second := mapCopy(byFlowRule["00001/"+ruleID]), mapCopy(byFlowRule["00002/"+ruleID])
		if first == nil || second == nil {
			t.Fatalf("%s: findings missing", ruleID)
		}
		if first["flow_id"] != "00001" || second["flow_id"] != "00002" {
			t.Fatalf("%s: flow ids %v %v", ruleID, first["flow_id"], second["flow_id"])
		}
		delete(first, "flow_id")
		delete(second, "flow_id")
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("%s: %v != %v", ruleID, first, second)
		}
	}
}

func mapCopy(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func TestMemoizedBodyResultsStayPreGate(t *testing.T) {
	t.Parallel()
	rules := []*scanner.Rule{
		{ID: "t14.status-gated", Severity: scanner.Low, Title: "Status gated marker", Body: []string{t14Marker + "-[0-9]+"}, Statuses: []int{200}},
		{ID: "t14.type-gated", Severity: scanner.Low, Title: "Type gated marker", Body: []string{t14Marker + "-[0-9]+"}, ContentTypes: []string{"text/javascript"}},
	}
	dataDir := filepath.Join(t.TempDir(), ".odda")
	body := []byte(t14Marker + "-7 same bytes every flow\n")
	var records []flowstore.Record
	for _, sp := range []struct {
		id     string
		status int
		ctype  string
	}{{"00001", 500, "text/html"}, {"00002", 200, "text/html"}, {"00003", 200, "text/javascript"}, {"00004", 500, "text/javascript"}} {
		records = append(records, storedFlow(t, dataDir, sp.id, body, storedFlowOpts{contentType: sp.ctype, statusCode: sp.status, query: "t14param=yes"}))
	}
	s := scanner.New(dataDir)
	memoRegister(t, s, rules...)
	index, _ := drainFindings(t, s, dataDir, records, 4, 120*time.Second)

	fired := map[string]bool{}
	for _, rec := range index {
		fired[asStr(rec["flow_id"])+"/"+asStr(rec["rule_id"])] = true
	}
	want := map[string]bool{"00002/t14.status-gated": true, "00003/t14.status-gated": true, "00003/t14.type-gated": true, "00004/t14.type-gated": true}
	if !reflect.DeepEqual(fired, want) {
		t.Fatalf("fired %v", fired)
	}
	for _, rec := range index {
		if detail := asStr(findingEvidence(t, rec, 0)["detail"]); detail != t14Marker+"-7" {
			t.Fatalf("evidence %q", detail)
		}
	}
}

func TestDatasetRuleGateDifferenceStaysPerFlow(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join(e2efix.FixturesDir(), "ticket05-jquery-old.js"))
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), ".odda")
	var records []flowstore.Record
	for _, sp := range []struct {
		id    string
		ctype string
	}{{"00001", "text/javascript"}, {"00002", "text/plain"}, {"00003", "text/javascript"}} {
		records = append(records, storedFlow(t, dataDir, sp.id, body, storedFlowOpts{contentType: sp.ctype, query: "t14param=yes"}))
	}
	s := scanner.New(dataDir)
	memoRegister(t, s, slotRules(t, "retirejs")...)
	index, _ := drainFindings(t, s, dataDir, records, 2, 120*time.Second)

	var fired []string
	for _, rec := range index {
		if rec["rule_id"] == "js.outdated-library" {
			fired = append(fired, asStr(rec["flow_id"]))
		}
	}
	if !reflect.DeepEqual(fired, []string{"00001", "00003"}) {
		t.Fatalf("fired %v", fired)
	}
	var first, third map[string]any
	for _, rec := range index {
		switch rec["flow_id"] {
		case "00001":
			first = mapCopy(rec)
		case "00003":
			third = mapCopy(rec)
		}
	}
	if first == nil || third == nil {
		t.Fatalf("index %v", index)
	}
	for _, rec := range index {
		if rec["flow_id"] == "00002" {
			t.Fatalf("plain-text flow fired: %v", rec)
		}
	}
	delete(first, "flow_id")
	delete(third, "flow_id")
	if !reflect.DeepEqual(first, third) {
		t.Fatalf("%v != %v", first, third)
	}
}

func TestScanBeyondTheFacetNeverReplaysStaleFindings(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.Call("rule_install", map[string]any{"name": "t14-beyond-facet", "source": ruleBeyondFacet})
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	proxy := h.ProxyURL()
	rawURL := fx.Base() + "/" + fxStackTrace + "?t14param=yes"
	e2efix.Curl(t, rawURL, proxy, "-H", "X-T14-Secret: yes", "-o", "/dev/null")
	e2efix.Curl(t, rawURL, proxy, "-o", "/dev/null")
	for len(h.FlowsWith("t14param=yes")) < 2 {
		time.Sleep(50 * time.Millisecond)
	}
	settleScanner(h)

	flows := h.FlowsWith("t14param=yes")
	first, second := asStr(flows[0]["id"]), asStr(flows[1]["id"])
	var fired []string
	for _, rec := range findingsIndex(t, h.DataDir) {
		fired = append(fired, asStr(rec["flow_id"]))
	}
	if !reflect.DeepEqual(fired, []string{first}) || len(h.FindingsFor(first)) != 1 {
		t.Fatalf("index %v (flows %s, %s)", fired, first, second)
	}
	if got := h.FindingsFor(second); len(got) != 0 {
		t.Fatalf("beyond-the-facet scan replayed onto flow %s: %v", second, got)
	}
	if h.FindingsFor(first)[0]["rule_id"] != "t14.beyond-facet" {
		t.Fatalf("finding %v", h.FindingsFor(first)[0])
	}
	if entries, _ := h.state.Scanner.MemoStats(); entries != 0 {
		t.Fatalf("a scan that reads request headers was memoized: %d entries", entries)
	}
}

const ruleBeyondFacet = `const RULES = [
  {
    id: "t14.beyond-facet",
    severity: Severity.LOW,
    title: "Beyond the facet",
    scan(view) {
      const body = view.body;
      const hit = view.request_headers.some(([name]) => name.toLowerCase() === "x-t14-secret");
      if (body === null || !hit) return [];
      return [
        {
          rule_id: this.id,
          flow_id: String(view.record.id),
          severity: "low",
          title: this.title,
          evidence: [{ where: "request_headers", offset: 0, detail: "secret" }],
        },
      ];
    },
  },
];`

func TestFacetPureScanIsScannedOncePerBodyAndFacet(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.Call("rule_install", map[string]any{"name": "t14-pure", "source": ruleFacetPure})
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	rawURL := fx.Base() + "/" + fxStackTrace + "?t14param=yes"
	for range 3 {
		e2efix.Curl(t, rawURL, h.ProxyURL(), "-o", "/dev/null")
	}
	for len(h.FlowsWith("t14param=yes")) < 3 {
		time.Sleep(50 * time.Millisecond)
	}
	settleScanner(h)

	var fired []string
	for _, rec := range findingsIndex(t, h.DataDir) {
		if rec["rule_id"] == "t14.pure" {
			fired = append(fired, asStr(rec["flow_id"]))
		}
	}
	flows := h.FlowsWith("t14param=yes")
	if len(fired) != 3 {
		t.Fatalf("findings %v for flows %v", fired, flows)
	}
	sort.Strings(fired)
	ids := []string{asStr(flows[0]["id"]), asStr(flows[1]["id"]), asStr(flows[2]["id"])}
	sort.Strings(ids)
	if !reflect.DeepEqual(fired, ids) {
		t.Fatalf("findings %v vs flows %v", fired, ids)
	}
	for _, id := range ids {
		if got := h.FindingsFor(id); len(got) != 1 || asStr(findingEvidence(t, got[0], 0)["detail"]) != "Traceback" {
			t.Fatalf("flow %s findings %v", id, got)
		}
	}
	recs, err := flowstore.ReadRecords(h.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]bool{ids[0]: true, ids[1]: true, ids[2]: true}
	facets := map[scanner.DatasetFacet]bool{}
	for _, rec := range recs {
		if wanted[rec.ID] {
			facets[scanner.NewFlowView(h.DataDir, rec).DatasetFacet()] = true
		}
	}
	if entries, _ := h.state.Scanner.MemoStats(); entries != len(facets) {
		t.Fatalf("%d memo entries for %d distinct facets (flows %v)", entries, len(facets), ids)
	}
}

const ruleFacetPure = `const TRACE = compile_pattern("Traceback");
const RULES = [
  {
    id: "t14.pure",
    severity: Severity.LOW,
    title: "Facet pure",
    scan(view) {
      const body = view.body;
      const mime = view.content_type;
      if (body === null || mime === null || !mime.startsWith("text/html")) return [];
      const match = TRACE.search(body);
      if (match === null) return [];
      return [
        {
          rule_id: this.id,
          flow_id: String(view.record.id),
          severity: "low",
          title: this.title,
          evidence: [{ where: "response_body", offset: match.index, detail: match.text.slice(0, 20) }],
        },
      ];
    },
  },
];`

func TestRuleInstalledAfterBodySeenMatchesItsRearrival(t *testing.T) {
	t.Parallel()
	dataDir := filepath.Join(t.TempDir(), ".odda")
	early := &scanner.Rule{ID: "t14.seen-first", Severity: scanner.Low, Title: "Seen first", Body: []string{t14Marker + "-[0-9]+"}}
	body := []byte(t14Marker + "-7 body seen twice\n")
	s := scanner.New(dataDir)
	memoRegister(t, s, early)
	s.Observe(storedFlow(t, dataDir, "00001", body, storedFlowOpts{query: "t14param=yes"}))
	late := &scanner.Rule{ID: "t14.installed-late", Severity: scanner.Info, Title: "Installed late", Body: []string{t14Marker + "-7"}}
	memoRegister(t, s, late)
	s.Observe(storedFlow(t, dataDir, "00002", body, storedFlowOpts{query: "t14param=yes"}))
	stop := startScanner(s)
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	stop()

	var pairs []string
	for _, rec := range findingsIndex(t, dataDir) {
		pairs = append(pairs, asStr(rec["rule_id"])+"/"+asStr(rec["flow_id"]))
	}
	sort.Strings(pairs)
	if !reflect.DeepEqual(pairs, []string{"t14.installed-late/00002", "t14.seen-first/00001", "t14.seen-first/00002"}) {
		t.Fatalf("pairs %v", pairs)
	}
}

func TestSameBodyCapturedTwiceRecordsBothFlowsFindings(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	h.SeedSlot("disclosure")
	proxy := h.ProxyURL()
	var flows []map[string]any
	for _, marker := range []string{"t14-dup-one", "t14-dup-two"} {
		if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker="+marker, proxy); got != "200" {
			t.Fatalf("curl %q", got)
		}
		flows = append(flows, h.WaitFlow(marker))
	}
	first, second := flows[0], flows[1]

	firstFinding := h.WaitFinding(asStr(first["id"]))
	secondFinding := h.WaitFinding(asStr(second["id"]))

	if firstFinding["rule_id"] != "disclosure.stack-trace" || secondFinding["rule_id"] != "disclosure.stack-trace" {
		t.Fatalf("findings %v %v", firstFinding, secondFinding)
	}
	if firstFinding["flow_id"] != first["id"] || secondFinding["flow_id"] != second["id"] {
		t.Fatalf("findings %v %v", firstFinding, secondFinding)
	}
	a, b := mapCopy(firstFinding), mapCopy(secondFinding)
	delete(a, "flow_id")
	delete(b, "flow_id")
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("%v != %v", a, b)
	}
}
