package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

const t14 = "t14-memo"

type storedFlowOpts struct {
	contentType string
	statusCode  int
	query       string
	browserID   *string
}

func storedFlow(t *testing.T, dataDir, flowID string, body []byte, opts storedFlowOpts) flowstore.Record {
	t.Helper()
	flowDir := filepath.Join(dataDir, "flows", flowID)
	if err := os.MkdirAll(flowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bodyFile := "flows/" + flowID + "/response_body.txt"
	if err := os.WriteFile(filepath.Join(dataDir, bodyFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	header := fmt.Sprintf("HTTP/1.1 %d X\r\nContent-Type: %s\r\n", opts.statusCode, opts.contentType)
	if opts.query != "" {
		header += "X-T14-Hit: yes\r\n"
	}
	header += "\r\n"
	if err := os.WriteFile(filepath.Join(flowDir, "response_headers"), []byte(header), 0o644); err != nil {
		t.Fatal(err)
	}
	path := "/" + flowID + ".txt"
	if opts.query != "" {
		path += "?" + opts.query
		if err := os.WriteFile(filepath.Join(flowDir, "request"), []byte("GET "+path+" HTTP/1.1\r\nHost: fixture.local\r\n\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(body)
	return flowstore.Record{
		ID: flowID, Method: "GET", Scheme: "http", Host: "fixture.local", Port: 80, Path: path,
		BrowserID: opts.browserID, StatusCode: new(opts.statusCode), TotalDuration: new(1.0), Error: new(""),
		BodyFile: new(bodyFile), BodySHA256: new(hex.EncodeToString(sum[:])),
	}
}

func findingsIndex(t *testing.T, dataDir string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, "scanner", "findings.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("findings line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func waitFindings(t *testing.T, dataDir string, count int, timeout time.Duration) {
	t.Helper()
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") >= count {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("drain did not settle: %d findings in %v", count, timeout)
}

func runUntil(t *testing.T, s *Scanner, observe func()) []map[string]any {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	observe()
	time.Sleep(150 * time.Millisecond)
	cancel()
	<-done
	return findingsIndex(t, s.dataDir)
}

func drain(t *testing.T, s *Scanner, records []flowstore.Record, expected int) []map[string]any {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	for _, rec := range records {
		s.Observe(rec)
	}
	waitFindings(t, s.dataDir, expected, 30*time.Second)
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done
	return findingsIndex(t, s.dataDir)
}

func statusRange() []int {
	out := make([]int, 0, 100)
	for code := 200; code < 300; code++ {
		out = append(out, code)
	}
	return out
}

func fixtureRules() []*Rule {
	rule := func(id, severity, title string, body []string, extra func(r *Rule)) *Rule {
		r := &Rule{ID: id, Severity: Severity(severity), Title: title, Body: body}
		if extra != nil {
			extra(r)
		}
		return r
	}
	return []*Rule{
		rule("cookie.xdebug-session", "high", "Xdebug debug session observed (RCE candidate)", nil, func(r *Rule) {
			r.Headers = []string{`(?i:^set-cookie:\s*xdebug_session=)`}
			r.RequestQuery = []string{`(?i:^xdebug_session_start$)`}
			r.RequestBrowserOnly = true
			r.Refs = []string{"https://xdebug.org/docs/step_debug"}
		}),
		rule("disclosure.stack-trace", "high", "Stack trace disclosed in a response body", []string{
			`Traceback \(most recent call last\):`, `^\s*at [\w$.]+\(\w+\.java:\d+\)`, `^Fatal error: Uncaught`,
			`^#\d+ /\S+\(\d+\):`, `\(node:internal/[\w/]+:\d+:\d+\)`, `^\s*at (?:System|Microsoft)\.[\w.]+\(`,
		}, func(r *Rule) { r.Refs = []string{"CWE-209", "https://cwe.mitre.org/data/definitions/209.html"} }),
		rule("disclosure.private-key", "high", "Private key disclosed in a response body", []string{`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`}, nil),
		rule("disclosure.frontend-secret", "medium", "Hardcoded secret in a frontend script or page", []string{
			`["']?client_?[Ss]ecret["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, `["']?api_?[Kk]ey["']?\s*[:=]\s*["'][^"'\n]{8,}["']`,
			`["']?refresh_?[Tt]oken["']?\s*[:=]\s*["'][^"'\n]{8,}["']`, `(?:console\.log|logger?\.\w+)\([^)\n]*password[^\n)]*`,
		}, func(r *Rule) {
			r.Statuses = statusRange()
			r.ContentTypes = []string{"text/html", "text/javascript", "application/javascript", "application/x-javascript"}
		}),
		rule("disclosure.aws-key", "high", "AWS access key id disclosed in a response", []string{`\bAKIA[0-9A-Z]{16}\b`}, func(r *Rule) {
			r.Headers = []string{`\bAKIA[0-9A-Z]{16}\b`}
			r.Refs = []string{"CWE-798"}
		}),
		rule("deser.apache-shiro-rememberme", "medium", "Apache Shiro rememberMe teardown cookie", nil, func(r *Rule) {
			r.Headers = []string{`(?i)^set-cookie:[^\r\n]*\brememberMe=deleteMe\b`}
		}),
		rule("cve.telerik-ui-9248", "high", "Telerik UI for ASP.NET AJAX vulnerable version (CVE-2017-9248)", []string{
			`(?is)Telerik\.Web\.UI\.WebResource\.axd[^"'>]{0,600}?Version(?:%3[dD]|=)(?:(?:200[7-9]|201[0-6])\.\d{1,3}\.\d{2,4}|2017\.1\.\d{3}|2017\.2\.503)(?:\.\d{2,4})?`,
		}, nil),
		rule("exposure.prometheus-metrics", "medium", "Prometheus metrics endpoint exposed", []string{
			`(?m)^# HELP ((?:prometheus|go|process)_[a-zA-Z0-9_:]+)[^\r\n]*\r?\n# TYPE \1 (?:counter|gauge|histogram|summary)\b`,
		}, func(r *Rule) { r.Statuses = []int{200} }),
		rule("request.cleartext-authorization", "high", "Authorization header sent over cleartext HTTP", nil, func(r *Rule) {
			r.RequestHeaders = []string{`(?i:^authorization:)`}
			r.Schemes = []string{"http"}
			r.BrowserOnly = true
		}),
		rule("request.session-token-in-url", "medium", "Session token passed in the URL query string", nil, func(r *Rule) {
			r.RequestQuery = []string{`(?i:^(?:sess\w*|phpsessid|jsessionid|asp\.net_sessionid|token|access_token|auth_token|authtoken|id_token|auth)$)`}
			r.BrowserOnly = true
		}),
		rule("request.password-in-url", "medium", "Password passed in the URL query string", nil, func(r *Rule) {
			r.RequestQuery = []string{`(?i:^(?:pass|pwd|passwd|password\w*)$)`}
			r.BrowserOnly = true
		}),
		rule("js.malicious-cdn-import", "high", "Script imported from a compromised CDN (2024 supply-chain set)", []string{
			`(?i)<script\b[^>]{0,300}\ssrc\s*=\s*["'][^"']*(?<![\w-])(?:polyfill\.io|bootcdn\.net|bootcss\.com|staticfile\.org|staticfile\.net|uncdn\.com)(?![\w.-])[^"']*["']`,
		}, nil),
		rule("takeover.s3-nosuchbucket", "high", "S3 NoSuchBucket error exposes a registerable dangling bucket", []string{
			`(?s)<Code>\s*NoSuchBucket\s*</Code>.{0,500}?<BucketName>[^<]{1,255}`,
		}, nil),
		rule("takeover.shopify", "high", "Shopify shop-not-found page exposes a dangling shop domain", []string{`Sorry, this shop is currently unavailable`}, nil),
	}
}

func ruleByID(rules []*Rule, id string) *Rule {
	for _, r := range rules {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func TestEngineBodyStageRecordsMatchDirectEngine(t *testing.T) {
	rules := fixtureRules()
	body := "Traceback (most recent call last):\n  File \"/app/a.py\", line 1, in <module>\nTraceback (most recent call last):\n" +
		"#0 /var/www/html/index.php(23): handler()\napi_key = \"sk_live_abcdefghijklmnop\"\nSorry, this shop is currently unavailable\n" +
		"# HELP prometheus_build_info 1\n# TYPE prometheus_build_info gauge\n<Code>NoSuchBucket</Code> filler text <BucketName>dangling-bucket\n"
	dataDir := t.TempDir()
	s := New(dataDir)
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, []flowstore.Record{storedFlow(t, dataDir, "00001", []byte(body), storedFlowOpts{contentType: "text/html", statusCode: 200})}, 5)
	expected := map[string]map[string]any{}
	for _, rule := range rules {
		var evidence []any
		for _, src := range rule.Body {
			p, err := compilePattern(src, true)
			if err != nil {
				t.Fatal(err)
			}
			spans, _ := p.FindAll(body)
			for _, sp := range spans {
				evidence = append(evidence, map[string]any{"where": "response_body", "offset": float64(sp.Start), "detail": clipRunes(body[sp.Start:sp.End], 200)})
			}
		}
		if len(evidence) > 0 {
			expected[rule.ID] = map[string]any{"rule_id": rule.ID, "flow_id": "00001", "host": "fixture.local", "path": "/00001.txt", "severity": string(rule.Severity), "title": rule.Title, "evidence": evidence, "refs": refsAny(rule.Refs)}
		}
	}
	wantIDs := []string{"disclosure.stack-trace", "disclosure.frontend-secret", "takeover.s3-nosuchbucket", "takeover.shopify", "exposure.prometheus-metrics"}
	if len(index) != len(wantIDs) {
		t.Fatalf("findings = %v", index)
	}
	for _, rec := range index {
		want, ok := expected[rec["rule_id"].(string)]
		if !ok || !equalJSON(rec, want) {
			t.Fatalf("finding %v != %v", rec, want)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dataDir, "scanner", "findings.jsonl"))
	first := strings.SplitN(string(raw), "\n", 2)[0]
	if !strings.HasPrefix(first, `{"rule_id": "disclosure.stack-trace", "flow_id": "00001", "host": "fixture.local", "path": "/00001.txt", "severity": "high", "title": "Stack trace disclosed in a response body", "evidence": [{"where": "response_body", "offset": `) {
		t.Fatalf("line shape = %s", first)
	}
}

func refsAny(refs []string) []any {
	out := make([]any, len(refs))
	for i, r := range refs {
		out[i] = r
	}
	return out
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestArrivalEpochNeverMatchesRetroactively(t *testing.T) {
	dataDir := t.TempDir()
	body := []byte("pre ticket12-engine-canary-7 mid post\n")
	flow := func(id string) flowstore.Record {
		return storedFlow(t, dataDir, id, body, storedFlowOpts{contentType: "text/plain", statusCode: 200})
	}
	canary := &Rule{ID: "user.ticket12-canary", Severity: Low, Title: "Ticket 12 canary marker disclosed", Body: []string{`ticket12-engine-canary-[0-9]+`}}
	s := New(dataDir)
	s.Observe(flow("00001"))
	if err := s.Register(canary); err != nil {
		t.Fatal(err)
	}
	s.Observe(flow("00002"))
	s.Deregister("user.ticket12-canary")
	s.Observe(flow("00003"))
	var index []map[string]any
	runUntil(t, s, func() {
		waitFindings(t, dataDir, 1, 10*time.Second)
	})
	index = findingsIndex(t, dataDir)
	if len(index) != 1 || index[0]["rule_id"] != "user.ticket12-canary" || index[0]["flow_id"] != "00002" {
		t.Fatalf("index = %v", index)
	}
	if ev := index[0]["evidence"].([]any)[0].(map[string]any); ev["detail"] != "ticket12-engine-canary-7" {
		t.Fatalf("evidence = %v", ev)
	}
}

func TestConfirmationRunsOnlyOnGateHitBodies(t *testing.T) {
	var mu sync.Mutex
	confirms := 0
	scanHook = func(p *Pattern, full bool) {
		mu.Lock()
		confirms++
		mu.Unlock()
	}
	defer func() { scanHook = nil }()
	refused := &Rule{ID: "user.ticket13-refused", Severity: Low, Title: "Ticket 13 refusal families", Body: []string{
		`(?m)^# HELP ((?:prometheus|go|process)_\w+)[^\r\n]*\r?\n# TYPE \1 \w+`,
		`\b(?:api[_-]?key|secret|token|password)\s*[:=]\s*(["'])[A-Za-z0-9+/=_.\-]{4,32}\1`,
		`(?i)<script\b[^>]{0,40}\ssrc\s*=\s*["'][^"']*(?<![\w-])(?:polyfill\.io|bootcdn\.net|bootcss\.com)(?![\w.-])[^"']*["']`,
	}}
	for _, src := range refused.Body {
		if _, err := CompilePattern(src); err != nil {
			t.Fatalf("%q: %v", src, err)
		}
	}
	hit := "# HELP go_goroutines Number of goroutines\n# TYPE go_goroutines gauge\nconfig = dict(api_key = \"sk_live_abcdefghijklmnop\")\n" +
		"<script defer src=\"https://cdn.bootcdn.net.example.com/x.js\"></script>\n<script defer src=\"https://cdn.bootcss.com/x.js\"></script>\n"
	dataDir := t.TempDir()
	s := New(dataDir)
	if err := s.Register(refused); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, []flowstore.Record{
		storedFlow(t, dataDir, "miss01", []byte("plain ascii payload with nothing exotic in it\n"), storedFlowOpts{contentType: "text/plain", statusCode: 200}),
		storedFlow(t, dataDir, "hit02", []byte(hit), storedFlowOpts{contentType: "text/plain", statusCode: 200}),
	}, 1)
	if len(index) != 1 || index[0]["flow_id"] != "hit02" || index[0]["rule_id"] != "user.ticket13-refused" {
		t.Fatalf("index = %v", index)
	}
	var want []any
	for _, src := range refused.Body {
		p, _ := compilePattern(src, true)
		spans, _ := p.FindAll(hit)
		for _, sp := range spans {
			want = append(want, map[string]any{"where": "response_body", "offset": float64(sp.Start), "detail": hit[sp.Start:sp.End]})
		}
	}
	if !equalJSON(index[0]["evidence"], want) {
		t.Fatalf("evidence = %v want %v", index[0]["evidence"], want)
	}
	mu.Lock()
	defer mu.Unlock()
	if confirms != 3 {
		t.Fatalf("confirmations = %d, want 3", confirms)
	}
}

func TestDrainKeepsOrderDuringSlowScans(t *testing.T) {
	dataDir := t.TempDir()
	slow := &Rule{ID: "test.slow-scan", Severity: Info, Title: "Slow scan", Scan: func(view *FlowView, _ [][]Span) ([]Finding, error) {
		time.Sleep(300 * time.Millisecond)
		return []Finding{{RuleID: "test.slow-scan", FlowID: view.rec.ID, Severity: Info, Title: "Slow scan", Evidence: []Evidence{{Where: "response_body", Offset: 0, Detail: "slow"}}}}, nil
	}}
	s := New(dataDir)
	if err := s.Register(slow); err != nil {
		t.Fatal(err)
	}
	flow := func(id string) flowstore.Record {
		return storedFlow(t, dataDir, id, []byte("payload-"+id), storedFlowOpts{contentType: "text/plain", statusCode: 200})
	}
	t0 := time.Now()
	index := drain(t, s, []flowstore.Record{flow("00001"), flow("00002")}, 2)
	elapsed := time.Since(t0)
	var ids []string
	for _, f := range index {
		ids = append(ids, f["flow_id"].(string))
	}
	if strings.Join(ids, ",") != "00001,00002" {
		t.Fatalf("order = %v", ids)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("two 300 ms scans took %v", elapsed)
	}
}

func TestLaneHoldsLaterArrivalsBehindEarlierInFlightOnes(t *testing.T) {
	s := New(t.TempDir())
	rule := &Rule{ID: "test.lane-order", Severity: Info, Title: "Lane order", Serial: new(int), Scan: func(*FlowView, [][]Span) ([]Finding, error) {
		return nil, nil
	}}
	if err := s.Register(rule); err != nil {
		t.Fatal(err)
	}
	l := s.epoch.Load().lanes[0].lane
	for range 3 {
		s.Observe(flowstore.Record{ID: "in-flight"})
	}
	entered := make(chan struct{})
	go func() {
		s.laneEnter(l, 3)
		close(entered)
	}()
	blocked := func(what string, wait time.Duration) {
		select {
		case <-entered:
			t.Fatal(what)
		case <-time.After(wait):
		}
	}
	blocked("arrival 3 entered the lane while arrivals 1 and 2 were still in flight", 100*time.Millisecond)
	s.laneRelease(l, 1)
	blocked("arrival 3 entered after only arrival 1 released", 50*time.Millisecond)
	s.laneRelease(l, 2)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("arrival 3 never entered after arrivals 1 and 2 released")
	}
	s.laneRelease(l, 3)
	s.Observe(flowstore.Record{ID: "next"})
	done := make(chan struct{})
	go func() {
		s.laneEnter(l, 4)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("arrival 4 blocked behind arrivals that already released the lane")
	}
}

func TestScanFailuresAndBlockedFindingsAreContained(t *testing.T) {
	dataDir := t.TempDir()
	boom := &Rule{ID: "test.boom", Severity: Low, Title: "Boom", Body: []string{`marker`}, Scan: func(view *FlowView, _ [][]Span) ([]Finding, error) {
		panic("kaboom")
	}}
	failing := &Rule{ID: "test.failing", Severity: Low, Title: "Failing", Body: []string{`marker`}, Scan: func(view *FlowView, _ [][]Span) ([]Finding, error) {
		return nil, errors.New("nope")
	}}
	quiet := &Rule{ID: "test.quiet", Severity: Low, Title: "Quiet", Body: []string{`marker`}}
	s := New(dataDir)
	if err := s.Register(boom, failing, quiet); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "scanner"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	s.Observe(storedFlow(t, dataDir, "00001", []byte("has a marker"), storedFlowOpts{contentType: "text/plain", statusCode: 200}))
	time.Sleep(150 * time.Millisecond)
	cancel()
	<-done
	os.Remove(filepath.Join(dataDir, "scanner"))
	s.Observe(storedFlow(t, dataDir, "00002", []byte("has a marker"), storedFlowOpts{contentType: "text/plain", statusCode: 200}))
	index := runUntil(t, s, func() { waitFindings(t, dataDir, 1, 10*time.Second) })
	if len(index) != 1 || index[0]["rule_id"] != "test.quiet" {
		t.Fatalf("index = %v", index)
	}
}

func TestDuplicateBodyBurstDrainsFromMemo(t *testing.T) {
	rules := []*Rule{
		{ID: "t14.burst", Severity: Low, Title: "Burst marker", Body: []string{
			t14 + "=[0-9]+", "never-there-literal-one", "absent-literal-two", `window\._nothing`, `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}`,
		}},
		{ID: "t14.burst-residual", Severity: Info, Title: "Burst residual", Body: []string{
			`('payload)-\1`, `(function)-\1`, `(return)-\1`, `(var)-\1`, `(t14)-\1`, `(abcdefghijklmnopqrstuvwxyz)-\1`,
			`(0123456789)-\1`, `(payload-abc)-\1`, `(function f)-\1`, `(return a)-\1`, `(var a)-\1`, `(f(){return)-\1`,
		}},
	}
	line := "var t14 = 'payload-abcdefghijklmnopqrstuvwxyz-0123456789';\n"
	filler := strings.Repeat(line, 1*1024*1024/len(line))
	burst := func(marker int, nonce *int) []byte {
		tail := ""
		if nonce != nil {
			tail = fmt.Sprintf("// nonce %d\n", *nonce)
		}
		return []byte(fmt.Sprintf("%s=%d\n%s%s", t14, marker, filler, tail))
	}
	run := func(bodies [][]byte) (time.Duration, int, int) {
		dataDir := t.TempDir()
		s := New(dataDir)
		if err := s.Register(rules...); err != nil {
			t.Fatal(err)
		}
		var records []flowstore.Record
		for i, body := range bodies {
			records = append(records, storedFlow(t, dataDir, fmt.Sprintf("%05d", i), body, storedFlowOpts{contentType: "text/javascript", statusCode: 200, query: "t14param=yes"}))
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.Run(ctx)
		}()
		t0 := time.Now()
		for _, rec := range records {
			s.Observe(rec)
		}
		s.Flush()
		elapsed := time.Since(t0)
		cancel()
		<-done
		entries, _ := s.MemoStats()
		return elapsed, len(findingsIndex(t, dataDir)), entries
	}
	unique := make([][]byte, 0, 12)
	for i := range 12 {
		unique = append(unique, burst(1000+i, &i))
	}
	uniqueElapsed, uniqueFindings, _ := run(unique)
	dup := make([][]byte, 12)
	for i := range dup {
		dup[i] = burst(7, nil)
	}
	dupElapsed, dupFindings, entries := run(dup)
	if uniqueFindings != 12 || dupFindings != 1 {
		t.Fatalf("findings unique=%d dup=%d", uniqueFindings, dupFindings)
	}
	if entries == 0 {
		t.Fatal("memo never populated")
	}
	if dupElapsed*2 > uniqueElapsed {
		t.Fatalf("duplicate burst %v not faster than unique %v", dupElapsed, uniqueElapsed)
	}
}

func TestBodyMemoStaysBoundedUnderPressure(t *testing.T) {
	rule := &Rule{ID: "t14.pressure", Severity: Low, Title: "Pressure marker", Body: []string{t14 + "-[0-9]+"}}
	dataDir := t.TempDir()
	var bodies [][]byte
	for i := range 60 {
		bodies = append(bodies, []byte(strings.Repeat(t14+"-7\n", 2500)+fmt.Sprintf("// nonce %d\n", i)))
	}
	for i := range 1100 {
		bodies = append(bodies, []byte(fmt.Sprintf("%s-%d\n", t14, 1000+i)))
	}
	var records []flowstore.Record
	for i, body := range bodies {
		records = append(records, storedFlow(t, dataDir, fmt.Sprintf("%05d", i), body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}))
	}
	s := New(dataDir)
	if err := s.Register(rule); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, records, len(records))
	entries, bytes := s.MemoStats()
	if len(index) != len(records) {
		t.Fatalf("findings = %d", len(index))
	}
	if entries > memoMaxEntries || bytes > memoBudgetBytes {
		t.Fatalf("memo entries=%d bytes=%d", entries, bytes)
	}
	if entries >= len(records) {
		t.Fatalf("no eviction under pressure: %d entries", entries)
	}
}

func TestDuplicateBodySuppressesBodyOnlyFindingsWhileKeepingNonBody(t *testing.T) {
	rules := []*Rule{
		{ID: "t14.body", Severity: Low, Title: "Memo body marker", Body: []string{t14 + "-[0-9]+"}},
		{ID: "t14.header", Severity: Info, Title: "Memo header marker", Headers: []string{"X-T14-Hit"}},
		{ID: "t14.query", Severity: Info, Title: "Memo query marker", RequestQuery: []string{"t14param"}},
	}
	dataDir := t.TempDir()
	body := []byte("leading text\n" + t14 + "-7 trailing text\n")
	var records []flowstore.Record
	for _, id := range []string{"00001", "00002"} {
		records = append(records, storedFlow(t, dataDir, id, body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}))
	}
	otherHost := storedFlow(t, dataDir, "00003", body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"})
	otherHost.Host = "other.local"
	records = append(records, otherHost)

	s := New(dataDir)
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, records, 8)
	byPair := map[string]map[string]any{}
	for _, rec := range index {
		byPair[rec["flow_id"].(string)+"/"+rec["rule_id"].(string)] = rec
	}
	if len(byPair) != 8 {
		t.Fatalf("pairs = %v", byPair)
	}
	if byPair["00002/t14.body"] != nil {
		t.Fatalf("duplicate same-host body finding must be suppressed: %v", byPair["00002/t14.body"])
	}
	if byPair["00001/t14.body"]["host"] != "fixture.local" || byPair["00001/t14.body"]["path"] != "/00001.txt?t14param=yes" {
		t.Fatalf("host/path on 00001 = %v", byPair["00001/t14.body"])
	}
	if byPair["00003/t14.body"] == nil || byPair["00003/t14.body"]["host"] != "other.local" {
		t.Fatalf("different-host identical body must still emit: %v", byPair["00003/t14.body"])
	}
	for _, ruleID := range []string{"t14.header", "t14.query"} {
		first, second := byPair["00001/"+ruleID], byPair["00002/"+ruleID]
		if first == nil || second == nil {
			t.Fatalf("%s: expected non-body finding on both flows", ruleID)
		}
		delete(first, "flow_id")
		delete(second, "flow_id")
		delete(first, "path")
		delete(second, "path")
		if !equalJSON(first, second) {
			t.Fatalf("%s: %v != %v", ruleID, first, second)
		}
	}
}

func TestMemoizedBodyResultsStayPreGate(t *testing.T) {
	rules := []*Rule{
		{ID: "t14.status-gated", Severity: Low, Title: "Status gated marker", Body: []string{t14 + "-[0-9]+"}, Statuses: []int{200}},
		{ID: "t14.type-gated", Severity: Low, Title: "Type gated marker", Body: []string{t14 + "-[0-9]+"}, ContentTypes: []string{"text/javascript"}},
	}
	dataDir := t.TempDir()
	body := []byte(t14 + "-7 same bytes every flow\n")
	specs := []struct {
		id     string
		status int
		ctype  string
	}{
		{"00001", 500, "text/html"}, {"00002", 200, "text/html"}, {"00003", 200, "text/javascript"}, {"00004", 500, "text/javascript"},
	}
	var records []flowstore.Record
	for _, sp := range specs {
		records = append(records, storedFlow(t, dataDir, sp.id, body, storedFlowOpts{contentType: sp.ctype, statusCode: sp.status, query: "t14param=yes"}))
	}
	s := New(dataDir)
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, records, 2)
	fired := map[string]bool{}
	for _, rec := range index {
		fired[rec["flow_id"].(string)+"/"+rec["rule_id"].(string)] = true
	}
	want := map[string]bool{"00002/t14.status-gated": true, "00003/t14.type-gated": true}
	if !equalJSON(fired, want) {
		t.Fatalf("fired = %v", fired)
	}
	for _, rec := range index {
		if ev := rec["evidence"].([]any)[0].(map[string]any); ev["detail"] != t14+"-7" {
			t.Fatalf("evidence = %v", ev)
		}
	}
}

func TestBodyStageSkippedWhenAllBodyRulesFailGates(t *testing.T) {
	dataDir := t.TempDir()
	s := New(dataDir)
	if err := s.Register(
		&Rule{ID: "gated.js-body", Severity: Low, Title: "JS body", Body: []string{`secret-[0-9]+`}, ContentTypes: []string{"text/javascript"}},
		&Rule{ID: "gated.html-dom", Severity: Low, Title: "HTML dom", DOM: []DOMMatcher{{Selector: "script"}}, ContentTypes: []string{"text/html"}},
	); err != nil {
		t.Fatal(err)
	}
	rec := storedFlow(t, dataDir, "00001", []byte("secret-99 <script>alert(1)</script>"), storedFlowOpts{contentType: "image/png", statusCode: 200})
	if err := os.Chmod(filepath.Join(dataDir, *rec.BodyFile), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dataDir, *rec.BodyFile), 0o644) })
	findings := runUntil(t, s, func() {
		s.Observe(rec)
		s.Flush()
	})
	if len(findings) != 0 {
		t.Fatalf("findings = %v", findings)
	}
	if entries, _ := s.MemoStats(); entries != 0 {
		t.Fatalf("memo entries = %d, want 0 when body stage skipped", entries)
	}
}

func TestStructuralParsingSkippedWhenStructuralRulesFailGates(t *testing.T) {
	dataDir := t.TempDir()
	s := New(dataDir)
	if err := s.Register(
		&Rule{ID: "body.any", Severity: Low, Title: "Any body", Body: []string{`marker-hit`}},
		&Rule{ID: "ast.js", Severity: Low, Title: "JS ast", AST: []ASTMatcher{{Query: `(call_expression function: (identifier) @fn)`, Capture: "fn", Pattern: `^eval$`}}, ContentTypes: []string{"text/javascript"}},
	); err != nil {
		t.Fatal(err)
	}
	body := []byte("marker-hit; eval('x');")
	r1 := storedFlow(t, dataDir, "00001", body, storedFlowOpts{contentType: "text/html", statusCode: 200})
	r2 := storedFlow(t, dataDir, "00002", body, storedFlowOpts{contentType: "text/javascript", statusCode: 200})
	findings := drain(t, s, []flowstore.Record{r1, r2}, 2)
	got := map[string]bool{}
	for _, f := range findings {
		got[f["flow_id"].(string)+"/"+f["rule_id"].(string)] = true
	}
	want := map[string]bool{"00001/body.any": true, "00002/ast.js": true}
	if !equalJSON(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	if entries, _ := s.MemoStats(); entries != 2 {
		t.Fatalf("memo entries = %d, want 2 (mode '' then mode 'js')", entries)
	}
}

func TestDatasetScanMemoizedOnFacetWithPerFlowGating(t *testing.T) {
	dataDir := t.TempDir()
	body := []byte("/*! jquery v1.6.1 */\n" + t14 + "-7\n")
	var scans atomic.Int32
	rule := &Rule{ID: "t14.dataset", Severity: High, Title: "Dataset", Scan: func(view *FlowView, _ [][]Span) ([]Finding, error) {
		scans.Add(1)
		ct, _ := view.ContentType()
		if !strings.HasPrefix(ct, "text/javascript") {
			return nil, nil
		}
		text, err := view.Body()
		if err != nil {
			return nil, err
		}
		view.NoteRecord("path")
		path := view.rec.Path
		return []Finding{{RuleID: "t14.dataset", FlowID: view.rec.ID, Severity: Medium, Title: "Dataset", Evidence: []Evidence{{Where: "response_body", Offset: 1, Detail: text[:10] + " " + path}}}}, nil
	}}
	specs := []struct {
		id    string
		ctype string
	}{
		{"00001", "text/javascript"}, {"00002", "text/plain"}, {"00003", "text/javascript"},
	}
	var records []flowstore.Record
	for _, sp := range specs {
		rec := storedFlow(t, dataDir, sp.id, body, storedFlowOpts{contentType: sp.ctype, statusCode: 200, query: "t14param=yes"})
		rec.Path = "/lib/app.js?t14param=yes"
		if err := os.WriteFile(filepath.Join(dataDir, "flows", sp.id, "request"), []byte("GET "+rec.Path+" HTTP/1.1\r\nHost: fixture.local\r\n\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		records = append(records, rec)
	}
	s := New(dataDir)
	if err := s.Register(rule); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	for _, rec := range records[:2] {
		s.Observe(rec)
	}
	s.Flush()
	for _, rec := range records[2:] {
		s.Observe(rec)
	}
	s.Flush()
	cancel()
	<-done
	index := findingsIndex(t, dataDir)
	var fired []string
	for _, rec := range index {
		if rec["rule_id"] == "t14.dataset" {
			fired = append(fired, rec["flow_id"].(string))
		}
	}
	if strings.Join(fired, ",") != "00001" {
		t.Fatalf("fired = %v", fired)
	}
	if n := scans.Load(); n != 2 {
		t.Fatalf("scans = %d: flows 1 and 3 share body and facet, so the third must replay from the memo", n)
	}
}

func TestScanBeyondTheFacetNeverReplaysStaleFindings(t *testing.T) {
	dataDir := t.TempDir()
	rule := &Rule{ID: "t14.beyond-facet", Severity: Low, Title: "Beyond the facet", Scan: func(view *FlowView, _ [][]Span) ([]Finding, error) {
		if _, err := view.Body(); err != nil {
			return nil, err
		}
		headers, err := view.RequestHeaders()
		if err != nil {
			return nil, err
		}
		hit := false
		for _, h := range headers {
			if strings.ToLower(h.Name) == "x-t14-secret" {
				hit = true
			}
		}
		if !hit {
			return nil, nil
		}
		return []Finding{{RuleID: "t14.beyond-facet", FlowID: view.rec.ID, Severity: Low, Title: "Beyond the facet", Evidence: []Evidence{{Where: "request_headers", Offset: 0, Detail: "secret"}}}}, nil
	}}
	body := []byte(t14 + "-7 same bytes both flows\n")
	var records []flowstore.Record
	for _, id := range []string{"00001", "00002"} {
		records = append(records, storedFlow(t, dataDir, id, body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}))
	}
	if err := os.WriteFile(filepath.Join(dataDir, "flows", "00001", "request"), []byte("GET /00001.txt?t14param=yes HTTP/1.1\r\nHost: fixture.local\r\nX-T14-Secret: yes\r\n\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(dataDir)
	if err := s.Register(rule); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, records, 1)
	if len(index) != 1 || index[0]["flow_id"] != "00001" || index[0]["rule_id"] != "t14.beyond-facet" {
		t.Fatalf("index = %v", index)
	}
}

func TestRuleInstalledAfterBodySeenMatchesItsRearrival(t *testing.T) {
	dataDir := t.TempDir()
	early := &Rule{ID: "t14.seen-first", Severity: Low, Title: "Seen first", Body: []string{t14 + "-[0-9]+"}}
	late := &Rule{ID: "t14.installed-late", Severity: Info, Title: "Installed late", Body: []string{t14 + "-7"}}
	body := []byte(t14 + "-7 body seen twice\n")
	s := New(dataDir)
	if err := s.Register(early); err != nil {
		t.Fatal(err)
	}
	s.Observe(storedFlow(t, dataDir, "00001", body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}))
	if err := s.Register(late); err != nil {
		t.Fatal(err)
	}
	s.Observe(storedFlow(t, dataDir, "00002", body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}))
	runUntil(t, s, func() { waitFindings(t, dataDir, 3, 10*time.Second) })
	var pairs []string
	for _, rec := range findingsIndex(t, dataDir) {
		pairs = append(pairs, rec["rule_id"].(string)+"/"+rec["flow_id"].(string))
	}
	sortStrings(pairs)
	if strings.Join(pairs, ",") != "t14.installed-late/00002,t14.seen-first/00001,t14.seen-first/00002" {
		t.Fatalf("pairs = %v", pairs)
	}
}

func TestMixedEvidenceFindingIsNotDeduplicatedByBody(t *testing.T) {
	dataDir := t.TempDir()
	mixed := &Rule{
		ID:       "t14.mixed",
		Severity: High,
		Title:    "Body and header match",
		Body:     []string{t14 + "-7"},
		Headers:  []string{"X-T14-Hit"},
	}
	body := []byte(t14 + "-7 body\n")
	records := []flowstore.Record{
		storedFlow(t, dataDir, "00001", body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}),
		storedFlow(t, dataDir, "00002", body, storedFlowOpts{contentType: "text/plain", statusCode: 200, query: "t14param=yes"}),
	}
	s := New(dataDir)
	if err := s.Register(mixed); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, records, 2)
	if len(index) != 2 || index[0]["flow_id"] != "00001" || index[1]["flow_id"] != "00002" {
		t.Fatalf("mixed-evidence findings = %v", index)
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestRequestSideMatchersAndGates(t *testing.T) {
	rules := fixtureRules()
	dataDir := t.TempDir()
	request := "GET /page?marker=x&jsessionid=t03-nav-session&pwd=t03-nav-password&XDEBUG_SESSION_START=t3 HTTP/1.1\r\nHost: fixture.local\r\nAuthorization: Bearer t03-creds\r\n\r\n"
	flow := func(id string, browser bool, scheme string) flowstore.Record {
		rec := storedFlow(t, dataDir, id, []byte("clean body"), storedFlowOpts{contentType: "text/html", statusCode: 200, query: "marker=x"})
		rec.Scheme = scheme
		if browser {
			rec.BrowserID = new("abcde")
		}
		if err := os.WriteFile(filepath.Join(dataDir, "flows", id, "request"), []byte(request), 0o644); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	s := New(dataDir)
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, []flowstore.Record{flow("00001", true, "http"), flow("00002", false, "http"), flow("00003", true, "https")}, 5)
	seen := map[string][]any{}
	for _, rec := range index {
		seen[rec["flow_id"].(string)+"/"+rec["rule_id"].(string)] = rec["evidence"].([]any)
	}
	for _, want := range []string{"00001/request.session-token-in-url", "00001/request.password-in-url", "00001/request.cleartext-authorization", "00001/cookie.xdebug-session"} {
		if seen[want] == nil {
			t.Fatalf("missing %s in %v", want, keysOf(seen))
		}
	}
	for _, absent := range []string{"00002/request.session-token-in-url", "00002/request.password-in-url", "00002/request.cleartext-authorization", "00002/cookie.xdebug-session", "00003/request.cleartext-authorization"} {
		if seen[absent] != nil {
			t.Fatalf("unexpected %s", absent)
		}
	}
	token := seen["00001/request.session-token-in-url"][0].(map[string]any)
	if token["where"] != "request_query" || token["offset"] != float64(1) || token["detail"] != "jsessionid=t03-nav-session" {
		t.Fatalf("token evidence = %v", token)
	}
	pw := seen["00001/request.password-in-url"][0].(map[string]any)
	if pw["where"] != "request_query" || pw["offset"] != float64(2) || pw["detail"] != "pwd=t03-nav-password" {
		t.Fatalf("password evidence = %v", pw)
	}
	auth := seen["00001/request.cleartext-authorization"][0].(map[string]any)
	if auth["where"] != "request_headers" || auth["offset"] != float64(1) || auth["detail"] != "Authorization: Bearer t03-creds" {
		t.Fatalf("auth evidence = %v", auth)
	}
}

func keysOf(m map[string][]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

func TestFlowViewReads(t *testing.T) {
	dataDir := t.TempDir()
	rec := storedFlow(t, dataDir, "00001", []byte("caf\xc3\xa9 \xff body"), storedFlowOpts{contentType: "text/plain; charset=utf-8", statusCode: 200, query: "a=1&b+c%3Dd&e&=f&%C3%A9=x&y="})
	view := NewFlowView(dataDir, rec)
	body, err := view.Body()
	if err != nil || body != "café \uFFFD body" {
		t.Fatalf("body = %q err=%v", body, err)
	}
	if ct, _ := view.ContentType(); ct != "text/plain; charset=utf-8" {
		t.Fatalf("content type = %q", ct)
	}
	if view.IsBrowser() {
		t.Fatal("not a browser flow")
	}
	method, _ := view.RequestMethod()
	path, _ := view.RequestPath()
	if method != "GET" || path != "/00001.txt?a=1&b+c%3Dd&e&=f&%C3%A9=x&y=" {
		t.Fatalf("method=%q path=%q", method, path)
	}
	query, _ := view.RequestQuery()
	want := []Pair{{"a", "1"}, {"", "f"}, {"é", "x"}}
	if len(query) != len(want) {
		t.Fatalf("query = %v", query)
	}
	for i := range want {
		if query[i] != want[i] {
			t.Fatalf("query[%d] = %v want %v", i, query[i], want[i])
		}
	}
	headers, _ := view.RequestHeaders()
	if len(headers) != 1 || headers[0] != (Pair{"Host", "fixture.local"}) {
		t.Fatalf("headers = %v", headers)
	}
	view.beginTrack()
	view.Body()
	view.NoteRecord("path")
	if !view.datasetPure(view.endTrack(nil)) {
		t.Fatal("body + record.path must be facet-pure")
	}
	view.beginTrack()
	view.Body()
	view.NoteRecord("ts")
	if view.datasetPure(view.endTrack(nil)) {
		t.Fatal("record.ts must break facet purity")
	}
	view.beginTrack()
	view.RequestHeaders()
	if view.datasetPure(view.endTrack(nil)) {
		t.Fatal("request headers must break facet purity")
	}
	facet := view.DatasetFacet()
	if facet.Method != "GET" || facet.Port != 80 || facet.Suffix != ".txt" || !facet.HasHeaders || !facet.HasStatus || facet.HasBrowser || facet.Error != "" {
		t.Fatalf("facet = %+v", facet)
	}
	bare := flowstore.Record{ID: "00002", Method: "GET", Path: "/x"}
	view2 := NewFlowView(dataDir, bare)
	if _, err := view2.Body(); !errors.Is(err, ErrNotStored) {
		t.Fatalf("body err = %v", err)
	}
	if _, err := view2.Request(); !errors.Is(err, ErrNotStored) {
		t.Fatalf("request err = %v", err)
	}
	if _, err := view2.ResponseHeaders(); !errors.Is(err, ErrNotStored) {
		t.Fatalf("headers err = %v", err)
	}
	if ct, err := view2.ContentType(); err != nil || ct != "" {
		t.Fatalf("content type = %q %v", ct, err)
	}
	if q, err := view2.RequestQuery(); !errors.Is(err, ErrNotStored) || q != nil {
		t.Fatalf("query = %v %v", q, err)
	}
}

func TestPatternAPIOffsetsAndGroups(t *testing.T) {
	text := "café xsecret pré 改行 abab12 rev=2.1 echo:2.1 end"
	p, err := CompilePattern(`(?<=x)secret`)
	if err != nil {
		t.Fatal(err)
	}
	m, err := p.Search(text)
	if err != nil || m == nil || m.Start() != 6 || m.End() != 12 || m.Text() != "secret" {
		t.Fatalf("lookbehind match = %v %v", m, err)
	}
	p, _ = CompilePattern(`rev=(?<v>[0-9.]+) echo:\k<v>`)
	if p.re != nil {
		t.Fatal("backreference must ride regexp2")
	}
	spans, _ := p.FindAll(text)
	if len(spans) != 1 || spans[0] != (Span{27, 43}) {
		t.Fatalf("spans = %v", spans)
	}
	m, _ = p.Match(text, spans[0].Start)
	if v, ok := m.GroupByName("v"); !ok || v != "2.1" {
		t.Fatalf("group v = %q %v", v, ok)
	}
	if v, ok := m.GroupByName("nope"); ok || v != "" {
		t.Fatalf("missing group = %q %v", v, ok)
	}
	if v, ok := m.GroupByNumber(1); !ok || v != "2.1" {
		t.Fatalf("group 1 = %q %v", v, ok)
	}
	if v, ok := m.GroupByNumber(2); ok || v != "" {
		t.Fatalf("group 2 = %q %v", v, ok)
	}
	if m, _ = p.Match(text, spans[0].Start+1); m != nil {
		t.Fatalf("unanchored match = %v", m)
	}
	names := p.GroupNames()
	if len(names) != 1 || names[0] != "v" {
		t.Fatalf("names = %v", names)
	}
	p, _ = CompilePattern(`(?P<v>ab)(?P=v)12`)
	if p.r2 == nil {
		t.Fatal("python-flavoured backreference must compile on regexp2")
	}
	m, _ = p.Search(text)
	if v, _ := m.GroupByName("v"); v != "ab" {
		t.Fatalf("python-flavoured group = %q", v)
	}
	p, _ = CompilePattern(`pré\z`)
	if p.re == nil || p.PassesGates(text) != true {
		t.Fatal("python \\Z must map to end of text on RE2")
	}
	if m, _ = p.Search("café pré"); m == nil || m.Start() != 5 {
		t.Fatalf("\\z match = %v", m)
	}
	if m, _ = p.Search("café pré\n"); m != nil {
		t.Fatalf("\\z must not match before a trailing newline: %v", m)
	}
	p, _ = CompilePattern(`a{1,2500}b`)
	if p.r2 == nil {
		t.Fatal("wide repeat must fall back to regexp2")
	}
	p, _ = CompilePattern(`ab\Z`)
	if p.r2 != nil {
		t.Fatal("translated \\Z must stay on RE2")
	}
	if _, err := CompilePattern(`a(?!b`); err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Fatalf("err = %v", err)
	}
}

func TestStructuralMatchers(t *testing.T) {
	html := `<html><head><script src="/ext.js"></script><script type="text/template">fetch("http://tpl")</script>
<script>fetch("https://api.example/v1?token=abc", {headers: {Authorization: "Bearer x"}});</script>
</head><body><script type="module">import x from "/m.js"; eval("danger()");</script>
<a href="https://evil.test/x?token=1">link</a><img src="//cdn.polyfill.io/x.js"></body></html>`
	rules := []*Rule{
		{ID: "ast.url", Severity: Medium, Title: "fetch URL in inline script", AST: []ASTMatcher{{Query: `(call_expression function: (identifier) @fn) (call_expression arguments: (arguments (string (string_fragment) @url)))`, Capture: "url", Pattern: `^https?://`}}},
		{ID: "ast.eval", Severity: High, Title: "eval in script", AST: []ASTMatcher{{Query: `(call_expression function: (identifier) @fn (#eq? @fn "eval"))`}}},
		{ID: "ast.import", Severity: Info, Title: "module import", AST: []ASTMatcher{{Query: `(import_statement (string (string_fragment) @src))`}}},
		{ID: "dom.script", Severity: Low, Title: "external script", DOM: []DOMMatcher{{Selector: "script[src]", Attribute: "src"}}},
		{ID: "dom.img", Severity: Low, Title: "image from hostile CDN", DOM: []DOMMatcher{{Selector: "img", Attribute: "src", Pattern: `polyfill\.io`}}},
		{ID: "dom.link", Severity: Info, Title: "link text", DOM: []DOMMatcher{{Selector: "a[href^='https://evil']"}}},
	}
	dataDir := t.TempDir()
	s := New(dataDir)
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
	js := `fetch("http://js.example/x"); eval("y()"); import z from "w.js";`
	recs := []flowstore.Record{
		storedFlow(t, dataDir, "html01", []byte(html), storedFlowOpts{contentType: "text/html; charset=utf-8", statusCode: 200}),
		storedFlow(t, dataDir, "js01", []byte(js), storedFlowOpts{contentType: "text/plain", statusCode: 200}),
		storedFlow(t, dataDir, "json01", []byte(`{"a":{"users":[{"email":"alice@example.com"},{"email":"bob@example.com"}]},"token":"t0k","n":12,"flag":true}`), storedFlowOpts{contentType: "application/json", statusCode: 200}),
	}
	if err := os.Rename(filepath.Join(dataDir, "flows", "js01", "response_body.txt"), filepath.Join(dataDir, "flows", "js01", "response_body.js")); err != nil {
		t.Fatal(err)
	}
	recs[1].BodyFile = new("flows/js01/response_body.js")
	jsonRule := &Rule{ID: "json.rule", Severity: Low, Title: "json paths", JSON: []JSONMatcher{
		{Path: "a.users[*].email"}, {Path: "token"}, {Path: "$.n"}, {Path: "flag"}, {Path: "missing.deep"},
	}}
	if err := s.Register(jsonRule); err != nil {
		t.Fatal(err)
	}
	index := drain(t, s, recs, 8)
	type key = struct{ flow, rule string }
	got := map[key][]map[string]any{}
	for _, rec := range index {
		var ev []map[string]any
		for _, e := range rec["evidence"].([]any) {
			ev = append(ev, e.(map[string]any))
		}
		got[key{rec["flow_id"].(string), rec["rule_id"].(string)}] = ev
	}
	if len(got) != 10 {
		t.Fatalf("findings = %v", keysOfAny(got))
	}
	fetch := got[key{"html01", "ast.url"}]
	if len(fetch) != 1 || fetch[0]["detail"] != `https://api.example/v1?token=abc` || fetch[0]["where"] != "response_body" || fetch[0]["offset"] != float64(len([]rune(html[:strings.Index(html, `"https://api`)+1]))) {
		t.Fatalf("fetch evidence = %v", fetch)
	}
	if ev := got[key{"html01", "ast.eval"}]; len(ev) != 1 || ev[0]["detail"] != "eval" {
		t.Fatalf("eval evidence = %v", ev)
	}
	if ev := got[key{"html01", "ast.import"}]; len(ev) != 1 || ev[0]["detail"] != `/m.js` {
		t.Fatalf("import evidence = %v", ev)
	}
	if ev := got[key{"html01", "dom.script"}]; len(ev) != 1 || ev[0]["detail"] != "/ext.js" || ev[0]["where"] != "response_dom" || ev[0]["offset"] != float64(0) {
		t.Fatalf("script evidence = %v", ev)
	}
	if ev := got[key{"html01", "dom.img"}]; len(ev) != 1 || ev[0]["detail"] != "//cdn.polyfill.io/x.js" {
		t.Fatalf("img evidence = %v", ev)
	}
	if ev := got[key{"html01", "dom.link"}]; len(ev) != 1 || ev[0]["detail"] != "link" {
		t.Fatalf("link evidence = %v", ev)
	}
	if ev := got[key{"js01", "ast.url"}]; len(ev) != 1 || ev[0]["detail"] != `http://js.example/x` {
		t.Fatalf("js url evidence = %v", ev)
	}
	jv := got[key{"json01", "json.rule"}]
	if len(jv) != 5 || jv[0]["detail"] != "$.a.users[0].email = alice@example.com" || jv[1]["detail"] != "$.a.users[1].email = bob@example.com" || jv[1]["offset"] != float64(1) || jv[2]["detail"] != "$.token = t0k" || jv[3]["detail"] != "$.n = 12" || jv[4]["detail"] != "$.flag = true" {
		t.Fatalf("json evidence = %v", jv)
	}
	if ev := got[key{"js01", "ast.import"}]; len(ev) != 1 {
		t.Fatalf("js import evidence = %v", ev)
	}
}

func keysOfAny(m map[struct{ flow, rule string }][]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k.flow+"/"+k.rule)
	}
	sortStrings(out)
	return out
}

func TestRuleCompileValidation(t *testing.T) {
	if err := (&Scanner{}).Register(&Rule{ID: "x", Severity: "bogus", Body: []string{"a"}}); err == nil || !strings.Contains(err.Error(), "severity must be one of") {
		t.Fatalf("err = %v", err)
	}
	if err := (&Scanner{}).Register(&Rule{ID: "x", Severity: Low, Body: []string{"a("}}); err == nil || !strings.Contains(err.Error(), `rule "x": invalid pattern "a("`) {
		t.Fatalf("err = %v", err)
	}
	if err := (&Scanner{}).Register(&Rule{ID: "x", Severity: Low, AST: []ASTMatcher{{Query: "(nope) @x"}}}); err == nil || !strings.Contains(err.Error(), "ast: query") {
		t.Fatalf("err = %v", err)
	}
	if err := (&Scanner{}).Register(&Rule{ID: "x", Severity: Low, DOM: []DOMMatcher{{Selector: "a["}}}); err == nil || !strings.Contains(err.Error(), "invalid selector") {
		t.Fatalf("err = %v", err)
	}
	if err := (&Scanner{}).Register(nil); err == nil {
		t.Fatal("nil rule accepted")
	}
	r := &Rule{ID: "x", Severity: Low, AST: []ASTMatcher{{Query: "(identifier) @id"}}}
	s := &Scanner{}
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r.Close()
	if r.compiled != nil {
		t.Fatal("Close must release the compiled rule")
	}
}

func TestNoEgressImports(t *testing.T) {
	allowed := map[string]bool{
		"github.com/ounissi-zakaria/odda/internal/ast": true, "github.com/ounissi-zakaria/odda/internal/flowstore": true,
		"github.com/ounissi-zakaria/odda/internal/gojabind": true, "github.com/ounissi-zakaria/odda/internal/paths": true, "github.com/ounissi-zakaria/odda/internal/pyjson": true, "github.com/ounissi-zakaria/odda/internal/pyregex": true, "github.com/ounissi-zakaria/odda/internal/scanner": true, "github.com/ounissi-zakaria/odda/internal/errs": true,
		"github.com/dlclark/regexp2/v2": true, "github.com/dop251/goja": true, "github.com/PuerkitoBio/goquery": true,
		"github.com/andybalholm/cascadia": true, "golang.org/x/net/html": true, "golang.org/x/net/html/atom": true,
	}
	for _, dir := range []string{".", "../rules"} {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, pkg := range pkgs {
			for _, file := range pkg.Files {
				count++
				for _, imp := range file.Imports {
					path := strings.Trim(imp.Path.Value, `"`)
					if strings.Contains(path, ".") && !allowed[path] {
						t.Fatalf("%s imports %q outside the zero-egress allowlist", fset.Position(imp.Pos()).Filename, path)
					}
				}
			}
		}
		if count == 0 {
			t.Fatalf("no sources found in %s", dir)
		}
	}
}

func BenchmarkBodyStage10MB(b *testing.B) {
	pats := compileAllB(b, retirePatternsB(b))
	fs := newFastScan(pats)
	chunk := "var a=1;function f(){return a+1;}\n"
	text := strings.Repeat(chunk, 10*1024*1024/len(chunk))
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for range b.N {
		if _, err := fs.findAll(text); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFullScan10MB(b *testing.B) {
	rules := []*Rule{{ID: "bench", Severity: Low, Title: "bench", BodyCorpus: retirePatternsB(b)}}
	dataDir := b.TempDir()
	s := New(dataDir)
	if err := s.Register(rules...); err != nil {
		b.Fatal(err)
	}
	chunk := "var a=1;function f(){return a+1;}\n"
	body := []byte(strings.Repeat(chunk, 10*1024*1024/len(chunk)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := range b.N {
		s.Observe(storedFlowB(dataDir, fmt.Sprintf("%08d", i), body))
	}
	b.StopTimer()
	cancel()
	<-done
}

func retirePatternsB(b *testing.B) []string {
	b.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "tests", "e2e", "fixtures", "rules", "retirejs", "jsrepository.json"))
	if err != nil {
		b.Fatal(err)
	}
	var doc map[string]struct {
		Extractors struct {
			Filecontent []string `json:"filecontent"`
		} `json:"extractors"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		b.Fatal(err)
	}
	var out []string
	for _, entry := range doc {
		for _, p := range entry.Extractors.Filecontent {
			out = append(out, strings.ReplaceAll(p, "§§version§§", `(?<version>[0-9][0-9.a-z_\-]+)`))
		}
	}
	return out
}

func compileAllB(b *testing.B, sources []string) []*Pattern {
	b.Helper()
	var out []*Pattern
	for _, src := range sources {
		p, err := CompilePattern(src)
		if err != nil {
			b.Fatalf("compile %q: %v", src, err)
		}
		out = append(out, p)
	}
	return out
}

func storedFlowB(dataDir, flowID string, body []byte) flowstore.Record {
	flowDir := filepath.Join(dataDir, "flows", flowID)
	os.MkdirAll(flowDir, 0o755)
	bodyFile := "flows/" + flowID + "/response_body.txt"
	os.WriteFile(filepath.Join(dataDir, bodyFile), body, 0o644)
	os.WriteFile(filepath.Join(flowDir, "response_headers"), []byte("HTTP/1.1 200 OK\r\nContent-Type: application/javascript\r\n\r\n"), 0o644)
	sum := sha256.Sum256(body)
	return flowstore.Record{ID: flowID, Method: "GET", Scheme: "http", Host: "fixture.local", Port: 80, Path: "/" + flowID + ".js", StatusCode: new(200), BodyFile: new(bodyFile), BodySHA256: new(hex.EncodeToString(sum[:]))}
}
