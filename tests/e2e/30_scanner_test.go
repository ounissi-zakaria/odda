package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/paths"
	"github.com/ounissi-zakaria/odda/internal/rules"
	"github.com/ounissi-zakaria/odda/internal/scanner"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

const fxStackTrace = "stack-trace.html"

const t06Canary = "odda-ticket06-canary"

var t06Body = "<html><body>ticket06 page; Traceback (most recent call last): " +
	"File \"/app/t06.py\"; canary " + t06Canary + " present</body></html>\n"

const ruleCanary = `const RULES = [
    {
        id: "user.ticket06-canary",
        severity: Severity.MEDIUM,
        title: "Ticket06 canary marker disclosed",
        body_patterns: ["odda-ticket06-canary"],
    },
];`

const ruleAlt = `const RULES = [
    {
        id: "user.ticket06-alt",
        severity: Severity.LOW,
        title: "Ticket06 alt marker disclosed",
        body_patterns: ["odda-ticket06-canary"],
    },
];`

const ruleColliding = `const RULES = [
    {
        id: "disclosure.stack-trace",
        severity: Severity.MEDIUM,
        title: "Collides with the disclosure slot's id",
        body_patterns: ["never-matches"],
    },
];`

const ruleDup = `const RULES = [
    {
        id: "user.ticket06-dup",
        severity: Severity.LOW,
        title: "Ticket06 duplicate-id probe",
        body_patterns: ["odda-ticket06-canary"],
    },
];`

const ruleBroken = "this is not javascript {{{"

const rulePack = `const RULES = [
    {
        id: "user.ticket06-sibling",
        severity: Severity.LOW,
        title: "Ticket06 sibling marker disclosed",
        body_patterns: ["odda-ticket06-canary"],
    },
    {
        id: "user.ticket06-raiser",
        severity: Severity.LOW,
        title: "Raises while scanning",
        body_patterns: ["odda-ticket06-canary"],
        scan(view) {
            throw new Error("ticket06 rule boom");
        },
    },
];`

func statusOnly() []string { return []string{"-o", "/dev/null", "-w", "%{http_code}"} }

func scanCurlStatus(t *testing.T, rawURL, proxy string) string {
	t.Helper()
	r := e2efix.Curl(t, rawURL, proxy, statusOnly()...)
	if r.ExitCode != 0 {
		t.Fatalf("curl %s: exit %d: %q %q", rawURL, r.ExitCode, r.Stdout, r.Stderr)
	}
	return r.Stdout
}

func scannerFetch(t *testing.T, h *Harness, proxy, rawURL, marker string) map[string]any {
	t.Helper()
	r := e2efix.Curl(t, rawURL, proxy, statusOnly()...)
	if r.Stdout != "200" {
		t.Fatalf("curl failed: %q %q", r.Stdout, r.Stderr)
	}
	return h.WaitFlow(marker)
}

func assertSilent(t *testing.T, h *Harness, flowID, ruleID string) {
	t.Helper()
	time.Sleep(500 * time.Millisecond)
	for _, f := range h.FindingsFor(flowID) {
		if f["rule_id"] == ruleID {
			t.Fatalf("%s fired unexpectedly on flow %s", ruleID, flowID)
		}
	}
}

func slotPath(h *Harness, name string) string {
	return filepath.Join(h.DataDir, "rules", name, "rule.js")
}

func waitRuleFinding(t *testing.T, h *Harness, flowID, ruleID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, f := range h.FindingsFor(flowID) {
			if f["rule_id"] == ruleID {
				return f
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q finding for flow %q", ruleID, flowID)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func drive(t *testing.T, h *Harness, fx *e2efix.Server, marker string) map[string]any {
	t.Helper()
	e2efix.Curl(t, fx.Base()+"/?marker="+marker, h.ProxyURL(), "-o", "/dev/null")
	return h.WaitFlow(marker)
}

func hasStr(list []any, want string) bool {
	for _, v := range list {
		if s, ok := v.(string); ok && s == want {
			return true
		}
	}
	return false
}

func findingEvidence(t *testing.T, finding map[string]any, index int) map[string]any {
	t.Helper()
	list, ok := finding["evidence"].([]any)
	if !ok || index >= len(list) {
		t.Fatalf("finding %v: evidence %d missing", finding, index)
	}
	ev, ok := list[index].(map[string]any)
	if !ok {
		t.Fatalf("finding %v: evidence %d not an object", finding, index)
	}
	return ev
}

func isIntOffset(t *testing.T, ev map[string]any) {
	t.Helper()
	if _, ok := ev["offset"].(float64); !ok {
		t.Fatalf("evidence offset not an integer: %v", ev)
	}
}

var slotFamilies = []string{"cookies", "disclosure", "fingerprints", "request", "retirejs", "supplychain", "takeover"}

func fixtureSlotFile(family string) string {
	return filepath.Join(e2efix.FixturesDir(), "rules", family, "rule.js")
}

func slotRules(t *testing.T, family string) []*scanner.Rule {
	t.Helper()
	source, err := os.ReadFile(fixtureSlotFile(family))
	if err != nil {
		t.Fatal(err)
	}
	rs, slot, err := rules.LoadSlot(family, string(source), fixtureSlotFile(family))
	if err != nil {
		t.Fatalf("load %s slot: %v", family, err)
	}
	t.Cleanup(slot.Close)
	return rs
}

func allSlotRules(t *testing.T) []*scanner.Rule {
	t.Helper()
	var out []*scanner.Rule
	for _, family := range slotFamilies {
		out = append(out, slotRules(t, family)...)
	}
	return out
}

func ruleByID(t *testing.T, rules []*scanner.Rule, id string) *scanner.Rule {
	t.Helper()
	for _, r := range rules {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("rule %q not in the slot rules", id)
	return nil
}

func findingsIndex(t *testing.T, dataDir string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, "scanner", "findings.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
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

type storedFlowOpts struct {
	contentType string
	statusCode  int
	query       string
}

func storedFlow(t *testing.T, dataDir, flowID string, body []byte, opts storedFlowOpts) flowstore.Record {
	t.Helper()
	if opts.contentType == "" {
		opts.contentType = "text/plain"
	}
	if opts.statusCode == 0 {
		opts.statusCode = 200
	}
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
		request := "GET " + path + " HTTP/1.1\r\nHost: fixture.local\r\n\r\n"
		if err := os.WriteFile(filepath.Join(flowDir, "request"), []byte(request), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return flowstore.Record{
		ID: flowID, Method: "GET", Scheme: "http", Host: "fixture.local", Port: 80, Path: path,
		StatusCode: &opts.statusCode, TotalDuration: new(1.0), Error: new(""), BodyFile: &bodyFile,
	}
}

func startScanner(s *scanner.Scanner) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func drainFindings(t *testing.T, s *scanner.Scanner, dataDir string, records []flowstore.Record, expected int, timeout time.Duration) ([]map[string]any, time.Duration) {
	t.Helper()
	stop := startScanner(s)
	t0 := time.Now()
	for _, rec := range records {
		s.Observe(rec)
	}
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	settled, landed := false, 0
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil {
			if landed = strings.Count(string(raw), "\n"); landed >= expected {
				settled = true
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(t0)
	time.Sleep(100 * time.Millisecond)
	stop()
	if !settled {
		t.Fatalf("drain did not settle: %d/%d findings in %s", landed, expected, timeout)
	}
	return findingsIndex(t, dataDir), elapsed
}

func startSubprocessIn(t *testing.T, cwd, cfgHome string) *Harness {
	t.Helper()
	dataDir := filepath.Join(cwd, ".odda")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binPath, "mcp")
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "ODDA_CONFIG_HOME="+cfgHome)
	client := mcp.NewClient(&mcp.Implementation{Name: "odda-e2e", Version: "0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	h := &Harness{T: t, Ctx: context.Background(), DataDir: dataDir, CfgHome: cfgHome, session: session}
	var once sync.Once
	h.shutdown = func() { once.Do(func() { session.Close() }) }
	t.Cleanup(h.Shutdown)
	return h
}

type beat struct {
	at  time.Time
	gap time.Duration
}

type heartbeat struct {
	mu    sync.Mutex
	beats []beat
	stop  chan struct{}
	done  chan struct{}
}

func startHeartbeat(interval time.Duration) *heartbeat {
	hb := &heartbeat{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(hb.done)
		last := time.Now()
		for {
			select {
			case <-hb.stop:
				return
			case <-time.After(interval):
				now := time.Now()
				hb.mu.Lock()
				hb.beats = append(hb.beats, beat{now, now.Sub(last)})
				hb.mu.Unlock()
				last = now
			}
		}
	}()
	return hb
}

func (hb *heartbeat) finish() []beat {
	close(hb.stop)
	<-hb.done
	return hb.beats
}

func windowGaps(beats []beat, start, end time.Time) []time.Duration {
	var gaps []time.Duration
	for _, b := range beats {
		if !b.at.Before(start) && !b.at.After(end.Add(time.Millisecond)) {
			gaps = append(gaps, b.gap)
		}
	}
	return gaps
}

func maxGap(gaps []time.Duration) time.Duration {
	var max time.Duration
	for _, g := range gaps {
		if g > max {
			max = g
		}
	}
	return max
}

func TestStackTraceResponseLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	h.SeedSlot("disclosure")
	marker := "scan-tracer"
	if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "disclosure.stack-trace" || finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
	if finding["severity"] != "high" || finding["title"] == "" {
		t.Fatalf("finding %v", finding)
	}
	if !hasStr(asList(finding["refs"]), "CWE-209") {
		t.Fatalf("refs %v", finding["refs"])
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_body" || !strings.Contains(asStr(first["detail"]), "Traceback") {
		t.Fatalf("evidence %v", first)
	}
	isIntOffset(t, first)
}

func TestMultiMatchAggregatesIntoOneFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	h.SeedSlot("disclosure")
	marker := "scan-aggregate"
	if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	evidence := asList(finding["evidence"])
	offsets := map[any]bool{}
	for _, e := range evidence {
		offsets[asMap(e)["offset"]] = true
	}
	if len(evidence) != 9 || len(offsets) != 9 {
		t.Fatalf("evidence %d, distinct offsets %d: %v", len(evidence), len(offsets), evidence)
	}
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestRequestSendFlowIsScanned(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	h.SeedSlot("disclosure")
	h.Call("request_new", map[string]any{"name": "scan-reqsend", "host": "127.0.0.1", "protocol": "http", "port": fx.Port})
	h.WriteRequest("scan-reqsend", []byte(fmt.Sprintf(
		"GET %s/%s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", fx.Path, fxStackTrace, fx.Port)))
	rec := asMap(h.Call("request_send", map[string]any{"name": "scan-reqsend", "timeout": 10}))

	finding := h.WaitFinding(asStr(rec["id"]))
	if finding["rule_id"] != "disclosure.stack-trace" || finding["flow_id"] != rec["id"] {
		t.Fatalf("finding %v for record %v", finding, rec)
	}
}

func TestCleanAndErrorFlowsProduceNoFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.SeedSlot("disclosure")
	proxy := h.ProxyURL()
	if got := scanCurlStatus(t, fx.Base()+"/?marker=scan-clean", proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	clean := h.WaitFlow("scan-clean")
	if clean["error"] != nil {
		t.Fatalf("clean flow %v", clean)
	}

	e2efix.Curl(t, "http://127.0.0.1:9/?marker=scan-err", proxy, "-o", "/dev/null")
	errFlow := h.WaitFlow("scan-err")
	if errFlow["status_code"] != nil || asStr(errFlow["error"]) == "" {
		t.Fatalf("error flow %v", errFlow)
	}

	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(h.DataDir, "scanner")); err == nil {
		t.Fatal("scanner dir must appear lazily on the first finding")
	}
}

func TestScanFailureNeverTouchesCapture(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace}, "")
	h.SeedSlot("disclosure")
	blocked := filepath.Join(h.DataDir, "scanner")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	marker := "scan-blocked"
	if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	if flow["status_code"] != float64(200) || flow["body_file"] == nil {
		t.Fatalf("flow %v", flow)
	}
	if _, err := os.Stat(filepath.Join(h.DataDir, asStr(flow["body_file"]))); err != nil {
		t.Fatalf("body file: %v", err)
	}

	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(blocked, "findings.jsonl")); err == nil {
		t.Fatal("findings.jsonl written through a blocked scanner dir")
	}

	if got := scanCurlStatus(t, fx.Base()+"/?marker=scan-after-block", h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}
	h.WaitFlow("scan-after-block")
}

func TestPrebootFlowsAreNotScanned(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	flows := filepath.Join(dataDir, "flows")
	seedDir := filepath.Join(flows, "00001")
	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(seedDir, "request"), "GET /checkout?marker=scan-preboot HTTP/1.1\r\nHost: shop.internal\r\n\r\n")
	writeFile(t, filepath.Join(seedDir, "response_headers"), "HTTP/1.1 500 Internal Server Error\r\nContent-Type: text/html\r\n\r\n")
	writeFile(t, filepath.Join(seedDir, "response_body.html"), "<pre>Traceback (most recent call last):\n</pre>")
	seededLine := `{"id": "00001", "method": "GET", "scheme": "http", "host": "shop.internal", "port": 80,` +
		` "path": "/checkout?marker=scan-preboot", "browser_id": null, "status_code": 500, "total_duration_ms": 12.0,` +
		` "body_file": "flows/00001/response_body.html", "error": null}`
	var seeded map[string]any
	if err := json.Unmarshal([]byte(seededLine), &seeded); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(flows, "flows.jsonl"), seededLine+"\n")

	h := StartOn(t, dataDir, e2efix.TempConfigHome(t))
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.SeedSlot("disclosure")
	if got := scanCurlStatus(t, fx.Base()+"/?marker=scan-postboot", h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}
	h.WaitFlow("scan-postboot")

	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(h.DataDir, "scanner")); err == nil {
		t.Fatal("pre-boot flow was scanned")
	}
	if h.FlowCount() != 2 {
		t.Fatalf("flow count %d", h.FlowCount())
	}
	if got := h.FlowRecord("00001"); !reflect.DeepEqual(got, seeded) {
		t.Fatalf("pre-boot record rewritten: %v", got)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScannerPackageHasNoEgressImports(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{
		"github.com/ounissi-zakaria/odda/internal/ast": true, "github.com/ounissi-zakaria/odda/internal/errs": true,
		"github.com/ounissi-zakaria/odda/internal/flowstore": true, "github.com/ounissi-zakaria/odda/internal/pyjson": true,
		"github.com/ounissi-zakaria/odda/internal/gojabind": true, "github.com/ounissi-zakaria/odda/internal/paths": true, "github.com/ounissi-zakaria/odda/internal/pyregex": true,
		"github.com/ounissi-zakaria/odda/internal/scanner": true,
		"github.com/dlclark/regexp2/v2":                    true, "github.com/dop251/goja": true, "github.com/PuerkitoBio/goquery": true,
		"github.com/andybalholm/cascadia": true, "golang.org/x/net/html": true, "golang.org/x/net/html/atom": true,
	}
	egress := map[string]bool{"net": true, "net/http": true, "os/exec": true}
	root, _ := filepath.Abs(filepath.Join("..", "..", "internal"))
	count := 0
	for _, pkg := range []string{"scanner", "rules"} {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, filepath.Join(root, pkg), func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pkgs {
			for _, file := range p.Files {
				count++
				for _, imp := range file.Imports {
					path := strings.Trim(imp.Path.Value, `"`)
					if strings.Contains(path, ".") && !allowed[path] {
						t.Errorf("%s imports %q outside the zero-egress allowlist", fset.Position(imp.Pos()).Filename, path)
					}
					if egress[path] {
						t.Errorf("%s imports egress-capable %q", fset.Position(imp.Pos()).Filename, path)
					}
				}
			}
		}
	}
	if count == 0 {
		t.Fatalf("no sources found under %s", root)
	}
}

func TestPrivateKeyBlockLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"private-key.html"}, "")
	h.SeedSlot("disclosure")
	marker := "scan-pk-pos"
	if got := scanCurlStatus(t, fx.Base()+"/private-key.html?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "disclosure.private-key" || finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
	if finding["severity"] != "high" || finding["title"] == "" || !hasStr(asList(finding["refs"]), "CWE-321") {
		t.Fatalf("finding %v", finding)
	}
	evidence := asList(finding["evidence"])
	if len(evidence) != 2 {
		t.Fatalf("evidence %v", evidence)
	}
	details := map[string]bool{}
	offsets := map[any]bool{}
	for _, e := range evidence {
		ev := asMap(e)
		details[asStr(ev["detail"])] = true
		offsets[ev["offset"]] = true
		if ev["where"] != "response_body" {
			t.Fatalf("evidence %v", ev)
		}
	}
	rsa, openssh := false, false
	for d := range details {
		rsa = rsa || strings.Contains(d, "RSA PRIVATE KEY")
		openssh = openssh || strings.Contains(d, "OPENSSH PRIVATE KEY")
	}
	if !rsa || !openssh || len(offsets) != 2 {
		t.Fatalf("evidence %v", evidence)
	}
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestPublicCertificateBlockDoesNotFire(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"public-cert.html"}, "")
	h.SeedSlot("disclosure")
	marker := "scan-pk-neg"
	if got := scanCurlStatus(t, fx.Base()+"/public-cert.html?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	time.Sleep(500 * time.Millisecond)
	if got := h.FindingsFor(asStr(flow["id"])); len(got) != 0 {
		t.Fatalf("findings %v", got)
	}
}

func TestFrontendSecretAssignmentLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"frontend-secret.js"}, "")
	h.SeedSlot("disclosure")
	marker := "scan-fs-pos"
	if got := scanCurlStatus(t, fx.Base()+"/frontend-secret.js?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "disclosure.frontend-secret" || finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
	if finding["severity"] != "medium" || finding["title"] == "" || !hasStr(asList(finding["refs"]), "CWE-798") {
		t.Fatalf("finding %v", finding)
	}
	evidence := asList(finding["evidence"])
	if len(evidence) != 6 {
		t.Fatalf("evidence %v", evidence)
	}
	var details []string
	for _, e := range evidence {
		ev := asMap(e)
		if ev["where"] != "response_body" {
			t.Fatalf("evidence %v", ev)
		}
		details = append(details, asStr(ev["detail"]))
	}
	joined := strings.Join(details, " ")
	for _, want := range []string{"client_secret", "refreshToken", "api_key", "apiKey"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("%q missing from %q", want, joined)
		}
	}
	if strings.Count(joined, "password") != 2 {
		t.Fatalf("password mentions in %q", joined)
	}
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestBenignKeyNamesDoNotFire(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"benign-keynames.js"}, "")
	h.SeedSlot("disclosure")
	marker := "scan-fs-neg"
	if got := scanCurlStatus(t, fx.Base()+"/benign-keynames.js?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	time.Sleep(500 * time.Millisecond)
	if got := h.FindingsFor(asStr(flow["id"])); len(got) != 0 {
		t.Fatalf("findings %v", got)
	}
	if _, err := os.Stat(filepath.Join(h.DataDir, "scanner")); err == nil {
		t.Fatal("scanner dir written without a finding")
	}
}

func TestFrontendSecretRequires2xx(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.SeedSlot("disclosure")
	secret := `const apiKey = "sk_live_26XyZ9Q8pL2mN4vB7cD3eF5g";`
	rawURL := dyn.TLSBase() + "/?marker=scan-fs-404&status=404&header=content-type:text/javascript&body=" + url.QueryEscape(secret)
	if got := scanCurlStatus(t, rawURL, h.ProxyURL()); got != "404" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow("scan-fs-404")
	time.Sleep(500 * time.Millisecond)
	if got := h.FindingsFor(asStr(flow["id"])); len(got) != 0 {
		t.Fatalf("findings %v", got)
	}
}

func TestAWSKeyInBodyLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"aws-key-body.txt"}, "")
	h.SeedSlot("disclosure")
	marker := "scan-aws-body"
	if got := scanCurlStatus(t, fx.Base()+"/aws-key-body.txt?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "disclosure.aws-key" || finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
	if finding["severity"] != "high" || finding["title"] == "" || !hasStr(asList(finding["refs"]), "CWE-798") {
		t.Fatalf("finding %v", finding)
	}
	if len(asList(finding["evidence"])) != 1 {
		t.Fatalf("evidence %v", finding["evidence"])
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_body" || first["detail"] != "AKIAIOSFODNN7EXAMPLE" {
		t.Fatalf("evidence %v", first)
	}
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestAWSKeyInResponseHeaderLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.SeedSlot("disclosure")
	rawURL := dyn.TLSBase() + "/?marker=scan-aws-hdr&header=x-access-key:AKIAIOSFODNN7EXAMPLE"
	if got := scanCurlStatus(t, rawURL, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow("scan-aws-hdr")
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "disclosure.aws-key" || finding["flow_id"] != flow["id"] || finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
	if len(asList(finding["evidence"])) != 1 {
		t.Fatalf("evidence %v", finding["evidence"])
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_headers" || first["detail"] != "AKIAIOSFODNN7EXAMPLE" {
		t.Fatalf("evidence %v", first)
	}
	isIntOffset(t, first)
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestXdebugSetcookieLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.SeedSlot("cookies")
	rawURL := dyn.TLSBase() + "/?marker=scan-xdbg-pos&header=set-cookie:" + url.QueryEscape("XDEBUG_SESSION=odda; path=/")
	if got := scanCurlStatus(t, rawURL, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow("scan-xdbg-pos")
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "cookie.xdebug-session" || finding["flow_id"] != flow["id"] || finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
	refs := false
	for _, ref := range asList(finding["refs"]) {
		refs = refs || strings.Contains(asStr(ref), "xdebug.org")
	}
	if !refs || len(asList(finding["evidence"])) != 1 {
		t.Fatalf("finding %v", finding)
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_headers" || !strings.Contains(asStr(first["detail"]), "XDEBUG_SESSION=") {
		t.Fatalf("evidence %v", first)
	}
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestOrdinarySetcookieDoesNotFire(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.SeedSlot("cookies")
	rawURL := dyn.TLSBase() + "/?marker=scan-xdbg-neg&header=set-cookie:" + url.QueryEscape("sessionid=abc123; Path=/")
	if got := scanCurlStatus(t, rawURL, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow("scan-xdbg-neg")
	time.Sleep(500 * time.Millisecond)
	if got := h.FindingsFor(asStr(flow["id"])); len(got) != 0 {
		t.Fatalf("findings %v", got)
	}
}

func TestShiroRemembermeDeleteMeLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.SeedSlot("fingerprints")
	proxy := h.ProxyURL()
	rawURL := dyn.TLSBase() + "/?marker=t04-shiro&header=set-cookie:rememberMe%3DdeleteMe%3B%20Path%3D%2F%3B%20Max-Age%3D0"
	if got := scanCurlStatus(t, rawURL, proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	flow := h.WaitFlow("t04-shiro")

	finding := h.WaitFinding(asStr(flow["id"]))
	if finding["rule_id"] != "deser.apache-shiro-rememberme" || finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
	if finding["severity"] != "medium" || finding["title"] == "" {
		t.Fatalf("finding %v", finding)
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_headers" || !strings.Contains(asStr(first["detail"]), "rememberMe=deleteMe") {
		t.Fatalf("evidence %v", first)
	}
	isIntOffset(t, first)

	cleanURL := dyn.TLSBase() + "/?marker=t04-shiro-clean&header=set-cookie:session%3Dabc123%3B%20Path%3D%2F"
	if got := scanCurlStatus(t, cleanURL, proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	clean := h.WaitFlow("t04-shiro-clean")
	time.Sleep(500 * time.Millisecond)
	for _, f := range h.FindingsFor(asStr(clean["id"])) {
		if f["rule_id"] == "deser.apache-shiro-rememberme" {
			t.Fatalf("shiro fired on the clean flow: %v", f)
		}
	}
}

var cdnImports = []struct{ domain, src string }{
	{"polyfill.io", "https://polyfill.io/v3/polyfill.min.js"},
	{"bootcdn.net", "https://cdn.bootcdn.net/jquery/3.7.1/jquery.min.js"},
	{"bootcss.com", "https://cdn.bootcss.com/jquery/3.7.1/jquery.min.js"},
	{"staticfile.org", "https://cdn.staticfile.org/jquery/3.7.1/jquery.min.js"},
	{"staticfile.net", "https://cdn.staticfile.net/jquery/3.7.1/jquery.min.js"},
	{"uncdn.com", "https://uncdn.com/jquery/3.7.1/jquery.min.js"},
}

func TestS3NosuchbucketFiresAndNormalS3ErrorDoesNot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"s3-nosuchbucket.xml", "s3-accessdenied.xml"}, "")
	h.SeedSlot("takeover")
	proxy := h.ProxyURL()
	flow := scannerFetch(t, h, proxy, fx.Base()+"/s3-nosuchbucket.xml?marker=t04-s3", "t04-s3")

	finding := h.WaitFinding(asStr(flow["id"]))
	if finding["rule_id"] != "takeover.s3-nosuchbucket" || finding["flow_id"] != flow["id"] || finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_body" {
		t.Fatalf("evidence %v", first)
	}
	isIntOffset(t, first)
	if d := asStr(first["detail"]); !strings.Contains(d, "NoSuchBucket") || !strings.Contains(d, "assets.dangling-target.example.com") {
		t.Fatalf("evidence %v", first)
	}

	miss := scannerFetch(t, h, proxy, fx.Base()+"/s3-accessdenied.xml?marker=t04-s3-clean", "t04-s3-clean")
	assertSilent(t, h, asStr(miss["id"]), "takeover.s3-nosuchbucket")
}

func TestShopifyShopNotFoundFires(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"shopify.html", "index.html"}, "")
	h.SeedSlot("takeover")
	proxy := h.ProxyURL()
	flow := scannerFetch(t, h, proxy, fx.Base()+"/shopify.html?marker=t04-shopify", "t04-shopify")

	finding := h.WaitFinding(asStr(flow["id"]))
	if finding["rule_id"] != "takeover.shopify" || finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
	unavailable := false
	for _, e := range asList(finding["evidence"]) {
		unavailable = unavailable || strings.Contains(asStr(asMap(e)["detail"]), "currently unavailable")
	}
	if !unavailable {
		t.Fatalf("evidence %v", finding["evidence"])
	}

	miss := scannerFetch(t, h, proxy, fx.Base()+"/index.html?marker=t04-shopify-clean", "t04-shopify-clean")
	assertSilent(t, h, asStr(miss["id"]), "takeover.shopify")
}

func TestEachCompromisedCdnImportFiresAndCleanCdnsDoNot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"cdn-clean.html"}, "")
	h.SeedSlot("supplychain")
	proxy := h.ProxyURL()
	for _, imp := range cdnImports {
		body := "<!DOCTYPE html>\n<html><head><script src=\"" + imp.src + "\"></script></head><body>cdn import</body></html>\n"
		bad := e2efix.FixtureSite(t, nil, body)
		marker := "t04-cdn-" + strings.ReplaceAll(imp.domain, ".", "-")
		flow := scannerFetch(t, h, proxy, bad.Base()+"/?marker="+marker, marker)
		bad.Stop()

		finding := h.WaitFinding(asStr(flow["id"]))
		if finding["rule_id"] != "js.malicious-cdn-import" || finding["severity"] != "high" {
			t.Fatalf("%s: finding %v", imp.domain, finding)
		}
		if d := asStr(findingEvidence(t, finding, 0)["detail"]); !strings.Contains(d, imp.domain) {
			t.Fatalf("%s: evidence %v", imp.domain, finding["evidence"])
		}
	}

	miss := scannerFetch(t, h, proxy, fx.Base()+"/cdn-clean.html?marker=t04-cdn-clean", "t04-cdn-clean")
	assertSilent(t, h, asStr(miss["id"]), "js.malicious-cdn-import")
}

func TestTelerikVulnerableVersionFiresAndUnknownDoesNot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"telerik-vuln.html", "telerik-unknown.html"}, "")
	h.SeedSlot("fingerprints")
	proxy := h.ProxyURL()
	flow := scannerFetch(t, h, proxy, fx.Base()+"/telerik-vuln.html?marker=t04-telerik", "t04-telerik")

	finding := h.WaitFinding(asStr(flow["id"]))
	if finding["rule_id"] != "cve.telerik-ui-9248" || finding["severity"] != "high" || !hasStr(asList(finding["refs"]), "CVE-2017-9248") {
		t.Fatalf("finding %v", finding)
	}
	if d := asStr(findingEvidence(t, finding, 0)["detail"]); !strings.Contains(d, "2013.2.611.35") {
		t.Fatalf("evidence %v", finding["evidence"])
	}

	miss := scannerFetch(t, h, proxy, fx.Base()+"/telerik-unknown.html?marker=t04-telerik-clean", "t04-telerik-clean")
	assertSilent(t, h, asStr(miss["id"]), "cve.telerik-ui-9248")
}

func TestPrometheusMetricsPageFiresAndProseDoesNot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"prometheus.txt", "prometheus-negative.txt"}, "")
	h.SeedSlot("fingerprints")
	proxy := h.ProxyURL()
	flow := scannerFetch(t, h, proxy, fx.Base()+"/prometheus.txt?marker=t04-prom", "t04-prom")

	finding := h.WaitFinding(asStr(flow["id"]))
	if finding["rule_id"] != "exposure.prometheus-metrics" || finding["severity"] != "medium" {
		t.Fatalf("finding %v", finding)
	}
	var details []string
	for _, e := range asList(finding["evidence"]) {
		details = append(details, asStr(asMap(e)["detail"]))
	}
	joined := strings.Join(details, " ")
	if !strings.Contains(joined, "# HELP go_goroutines") || !strings.Contains(joined, "# TYPE go_goroutines gauge") {
		t.Fatalf("evidence %q", joined)
	}

	miss := scannerFetch(t, h, proxy, fx.Base()+"/prometheus-negative.txt?marker=t04-prom-clean", "t04-prom-clean")
	assertSilent(t, h, asStr(miss["id"]), "exposure.prometheus-metrics")
}

func TestOutdatedJqueryFilecontentLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"ticket05-jquery-old.js"}, "")
	h.SeedSlot("retirejs")
	marker := "scan-t05-jq"
	if got := scanCurlStatus(t, fx.Base()+"/ticket05-jquery-old.js?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "js.outdated-library" || finding["flow_id"] != flow["id"] || finding["severity"] != "medium" {
		t.Fatalf("finding %v", finding)
	}
	evidence := asList(finding["evidence"])
	low, medium := false, false
	for _, e := range evidence {
		d := asStr(asMap(e)["detail"])
		if !strings.Contains(d, "jquery 1.6.1 (via filecontent)") {
			t.Fatalf("evidence %v", e)
		}
		low = low || strings.Contains(d, "low: ")
		medium = medium || strings.Contains(d, "medium: ")
		if asMap(e)["where"] != "response_body" {
			t.Fatalf("evidence %v", e)
		}
	}
	if len(evidence) != 7 || !low || !medium {
		t.Fatalf("evidence %v", evidence)
	}
	for _, ref := range []string{"CVE-2011-4969", "CVE-2019-11358", "CVE-2020-11023"} {
		if !hasStr(asList(finding["refs"]), ref) {
			t.Fatalf("refs %v lack %s", finding["refs"], ref)
		}
	}
	if got := len(h.FindingsFor(asStr(flow["id"]))); got != 1 {
		t.Fatalf("%d findings for flow", got)
	}
}

func TestSha1HashExtractorDetectsHashedVersion(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"retire-example-0.0.1.min.js"}, "")
	h.SeedSlot("retirejs")
	marker := "scan-t05-hash"
	if got := scanCurlStatus(t, fx.Base()+"/retire-example-0.0.1.min.js?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "js.outdated-library" || finding["severity"] != "low" {
		t.Fatalf("finding %v", finding)
	}
	first := findingEvidence(t, finding, 0)
	if !strings.Contains(asStr(first["detail"]), "retire-example 0.0.1 (via sha1)") {
		t.Fatalf("evidence %v", first)
	}
	if !strings.Contains(asStr(first["detail"]), "vulnerable below 0.0.2") {
		t.Fatalf("evidence %v", first)
	}
	if first["where"] != "response_body" || first["offset"] != float64(0) {
		t.Fatalf("evidence %v", first)
	}
	if !hasStr(asList(finding["refs"]), "CVE-XXXX-XXXX") {
		t.Fatalf("refs %v", finding["refs"])
	}
}

func TestFilenameExtractorDetectsPathVersion(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"retire-example-0.0.1.js"}, "")
	h.SeedSlot("retirejs")
	marker := "scan-t05-name"
	if got := scanCurlStatus(t, fx.Base()+"/retire-example-0.0.1.js?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	first := findingEvidence(t, finding, 0)
	if !strings.Contains(asStr(first["detail"]), "retire-example 0.0.1 (via filename)") || first["where"] != "request_path" {
		t.Fatalf("evidence %v", first)
	}
	if finding["severity"] != "low" {
		t.Fatalf("finding %v", finding)
	}
}

func TestCurrentAndAboveThresholdVersionsYieldNoFinding(t *testing.T) {
	t.Parallel()
	current, atBound, control := "ticket05-jquery-current.js", "retire-example-0.0.2.js", "ticket05-jquery-old.js"
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{current, atBound, control}, "")
	h.SeedSlot("retirejs")
	proxy := h.ProxyURL()
	for _, c := range []struct{ name, marker string }{
		{current, "scan-t05-current"}, {atBound, "scan-t05-bound"}, {control, "scan-t05-control"},
	} {
		if got := scanCurlStatus(t, fx.Base()+"/"+c.name+"?marker="+c.marker, proxy); got != "200" {
			t.Fatalf("curl %q", got)
		}
	}

	controlFlow := h.WaitFlow("scan-t05-control")
	h.WaitFinding(asStr(controlFlow["id"]))

	for _, marker := range []string{"scan-t05-current", "scan-t05-bound"} {
		flow := h.WaitFlow(marker)
		if stale := h.FindingsFor(asStr(flow["id"])); len(stale) != 0 {
			t.Fatalf("no outdated-library finding for %s: %v", marker, stale)
		}
	}
}

const ruleSeamProbe = `const BANNER = compile_pattern("jQuery v1\\.6\\.1");
const RULES = [
  {
    id: "user.t17-seam-probe",
    severity: Severity.LOW,
    title: "Seam probe",
    body_corpus: [BANNER],
    scan(view, bodySpans) {
      const row = bodySpans === null || bodySpans === undefined ? null : bodySpans[0];
      const path = row === null ? "gated" : "engine";
      const offset = row !== null && row.length > 0 ? row[0][0] : -1;
      return [
        {
          rule_id: this.id,
          flow_id: String(view.record.id),
          severity: "low",
          title: this.title,
          evidence: [{ where: "response_body", offset: offset, detail: path + ":" + (row === null ? 0 : row.length) }],
        },
      ];
    },
  },
];`

func TestFilecontentScansThroughTheSeamInOnePass(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"ticket05-jquery-old.js"}, "")
	h.SeedSlot("retirejs")
	h.Call("rule_install", map[string]any{"name": "seam-probe", "source": ruleSeamProbe})
	marker := "scan-t17-seam"
	if got := scanCurlStatus(t, fx.Base()+"/ticket05-jquery-old.js?marker="+marker, h.ProxyURL()); got != "200" {
		t.Fatalf("curl %q", got)
	}

	flow := h.WaitFlow(marker)
	finding := h.WaitFinding(asStr(flow["id"]))

	if finding["rule_id"] != "js.outdated-library" || finding["severity"] != "medium" {
		t.Fatalf("finding %v", finding)
	}
	evidence := asList(finding["evidence"])
	if len(evidence) != 7 {
		t.Fatalf("evidence %v", evidence)
	}
	for _, e := range evidence {
		if !strings.Contains(asStr(asMap(e)["detail"]), "jquery 1.6.1 (via filecontent)") {
			t.Fatalf("evidence %v", e)
		}
	}
	probe := waitRuleFinding(t, h, asStr(flow["id"]), "user.t17-seam-probe")
	first := findingEvidence(t, probe, 0)
	body, err := os.ReadFile(filepath.Join(e2efix.FixturesDir(), "ticket05-jquery-old.js"))
	if err != nil {
		t.Fatal(err)
	}
	if first["detail"] != "engine:1" || first["offset"] != float64(strings.Index(string(body), "jQuery v1.6.1")) {
		t.Fatalf("corpus did not ride the shared body-stage pass exactly once: %v", first)
	}
}

func TestRefusedAndPrefilteredFilecontentPatternsStillDetect(t *testing.T) {
	t.Parallel()
	entry := func(pattern string) map[string]any {
		return map[string]any{
			"extractors": map[string]any{"filecontent": []any{pattern}},
			"vulnerabilities": []any{map[string]any{
				"severity": "high", "below": "99",
				"identifiers": map[string]any{"summary": "t17 crafted advisory"}, "info": []any{},
			}},
		}
	}
	dataset := map[string]any{
		"plain": entry("plain-v§§version§§"),
		"loose": entry("§§version§§?"),
		"echo":  entry("rev=§§version§§ echo:\\1"),
	}
	slot := filepath.Join(t.TempDir(), "t17-craft")
	if err := os.Mkdir(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile(fixtureSlotFile("retirejs"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(slot, "rule.js"), string(fixture))
	raw, err := json.Marshal(dataset)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(slot, "jsrepository.json"), string(raw))

	rs, jsSlot, err := rules.LoadSlot("t17-craft", string(fixture), filepath.Join(slot, "rule.js"))
	if err != nil {
		t.Fatalf("load crafted slot: %v", err)
	}
	t.Cleanup(jsSlot.Close)
	rule := rs[0]

	dataDir := t.TempDir()
	for _, c := range []struct {
		marker, library, version string
		body                     []byte
		offset                   int
	}{
		{"plain", "plain", "1.2.3", []byte("banner plain-v1.2.3 tail"), 7},
		{"loose", "loose", "7.0.0beta", []byte("7.0.0beta rest"), 0},
		{"echo", "echo", "2.1", []byte("pre rev=2.1 echo:2.1 post"), 4},
	} {
		rec := storedFlow(t, dataDir, "t17"+c.marker, c.body, storedFlowOpts{contentType: "application/javascript"})
		view := scanner.NewFlowView(dataDir, rec)
		var spans [][]scanner.Span
		for _, p := range rule.Compiled.BodyCorpus {
			spans = append(spans, mustFindAll(t, c.marker, p, string(c.body)))
		}
		for _, routed := range [][][]scanner.Span{nil, spans} {
			findings, err := rule.Scan(view, routed)
			if err != nil {
				t.Fatalf("%s: scan: %v", c.marker, err)
			}
			if len(findings) != 1 {
				t.Fatalf("%s: findings %v", c.marker, findings)
			}
			finding := findings[0]
			if finding.RuleID != "js.outdated-library" || finding.Severity != scanner.High {
				t.Fatalf("%s: finding %+v", c.marker, finding)
			}
			if finding.Evidence[0].Where != "response_body" || finding.Evidence[0].Offset != c.offset {
				t.Fatalf("%s: evidence %+v", c.marker, finding.Evidence[0])
			}
			if want := c.library + " " + c.version + " (via filecontent)"; !strings.Contains(finding.Evidence[0].Detail, want) {
				t.Fatalf("%s: detail %q lacks %q", c.marker, finding.Evidence[0].Detail, want)
			}
		}
	}
}

func mustFindAll(t *testing.T, marker string, p *scanner.Pattern, body string) []scanner.Span {
	t.Helper()
	found, err := p.FindAll(body)
	if err != nil {
		t.Fatalf("%s: %v", marker, err)
	}
	return found
}

func TestRuleInstallAppliesToFlowsAfterInstallOnly(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, nil, t06Body)
	pre := drive(t, h, fx, "t06-pre-install")

	r := asMap(h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary}))
	if r["name"] != "canary" || asFloat(r["size"]) <= 0 {
		t.Fatalf("install %v", r)
	}
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.ticket06-canary"}) {
		t.Fatalf("install rules %v", r["rules"])
	}
	if !fileExists(slotPath(h, "canary")) {
		t.Fatal("slot file missing")
	}

	post := drive(t, h, fx, "t06-post-install")
	finding := waitRuleFinding(t, h, asStr(post["id"]), "user.ticket06-canary")
	if finding["flow_id"] != post["id"] || finding["severity"] != "medium" || finding["title"] != "Ticket06 canary marker disclosed" {
		t.Fatalf("finding %v", finding)
	}
	first := findingEvidence(t, finding, 0)
	if first["where"] != "response_body" || !strings.Contains(asStr(first["detail"]), t06Canary) {
		t.Fatalf("evidence %v", first)
	}

	for _, f := range h.FindingsFor(asStr(pre["id"])) {
		if f["rule_id"] == "user.ticket06-canary" {
			t.Fatalf("rule applied retroactively: %v", f)
		}
	}
}

func ruleRow(slot, id, severity, scope, state string, errText any) map[string]any {
	return map[string]any{"slot": slot, "id": id, "severity": severity, "scope": scope, "state": state, "error": errText}
}

func TestRuleInstallFromFileAndRuleListRows(t *testing.T) {
	t.Parallel()
	h := Start(t)
	r := asMap(h.SeedSlot("disclosure"))
	if r["name"] != "disclosure" || asFloat(r["size"]) <= 0 {
		t.Fatalf("install %v", r)
	}
	want := []any{"disclosure.stack-trace", "disclosure.private-key", "disclosure.frontend-secret", "disclosure.aws-key"}
	if !reflect.DeepEqual(asList(r["rules"]), want) {
		t.Fatalf("install rules %v", r["rules"])
	}
	source, err := os.ReadFile(slotPath(h, "disclosure"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "disclosure.stack-trace") {
		t.Fatalf("slot source %q", source)
	}

	rows := asList(h.Call("rule_list", map[string]any{}))
	expected := []any{
		ruleRow("disclosure", "disclosure.stack-trace", "high", "project", "active", nil),
		ruleRow("disclosure", "disclosure.private-key", "high", "project", "active", nil),
		ruleRow("disclosure", "disclosure.frontend-secret", "medium", "project", "active", nil),
		ruleRow("disclosure", "disclosure.aws-key", "high", "project", "active", nil),
	}
	if !reflect.DeepEqual(rows, expected) {
		t.Fatalf("rows %v\nwant %v", rows, expected)
	}
}

func TestSyntaxErrorInstallRejectedWithExpectedShape(t *testing.T) {
	t.Parallel()
	h := Start(t)
	err := h.CallErr("rule_install", map[string]any{"name": "bad", "source": ruleBroken})
	for _, want := range []string{"Failed to load rule slot 'bad'", "SyntaxError", rules.RuleFileSkeleton} {
		if !strings.Contains(err, want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if fileExists(slotPath(h, "bad")) {
		t.Fatal("broken slot reached disk")
	}
}

func TestCollidingRuleIdsRejectedNamingTheCollision(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.SeedSlot("disclosure")
	err := h.CallErr("rule_install", map[string]any{"name": "clash-slot", "source": ruleColliding})
	for _, want := range []string{"Rule id 'disclosure.stack-trace'", "already registered by rule slot 'disclosure'"} {
		if !strings.Contains(err, want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if fileExists(slotPath(h, "clash-slot")) {
		t.Fatal("colliding slot reached disk")
	}

	h.Call("rule_install", map[string]any{"name": "dup-a", "source": ruleDup})
	err = h.CallErr("rule_install", map[string]any{"name": "dup-b", "source": ruleDup})
	for _, want := range []string{"Rule id 'user.ticket06-dup'", "'dup-a'"} {
		if !strings.Contains(err, want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if fileExists(slotPath(h, "dup-b")) {
		t.Fatal("duplicate-id slot reached disk")
	}
}

func TestRuleRemoveKeepsPastFindingsStopsFuture(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, nil, t06Body)
	h.SeedSlot("disclosure")
	h.Call("rule_install", map[string]any{"name": "canary", "source": ruleCanary})
	before := drive(t, h, fx, "t06-remove-before")
	waitRuleFinding(t, h, asStr(before["id"]), "user.ticket06-canary")

	r := h.Call("rule_remove", map[string]any{"name": "canary"})
	want := map[string]any{"name": "canary", "scope": "project", "removed": true, "rules": []any{"user.ticket06-canary"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("remove %v", r)
	}
	if _, err := os.Stat(filepath.Dir(slotPath(h, "canary"))); err == nil {
		t.Fatal("slot dir left behind")
	}

	after := drive(t, h, fx, "t06-remove-after")
	waitRuleFinding(t, h, asStr(after["id"]), "disclosure.stack-trace")
	for _, f := range h.FindingsFor(asStr(after["id"])) {
		if f["rule_id"] == "user.ticket06-canary" {
			t.Fatalf("removed rule fired: %v", f)
		}
	}
	kept := false
	for _, f := range h.FindingsFor(asStr(before["id"])) {
		kept = kept || f["rule_id"] == "user.ticket06-canary"
	}
	if !kept {
		t.Fatal("past finding was removed")
	}
}

func TestRaisingRuleIsContainedPerRule(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, nil, t06Body)
	h.SeedSlot("disclosure")
	r := h.Call("rule_install", map[string]any{"name": "pack", "source": rulePack})
	if !reflect.DeepEqual(asMap(r)["rules"], []any{"user.ticket06-sibling", "user.ticket06-raiser"}) {
		t.Fatalf("install %v", r)
	}

	flow := drive(t, h, fx, "t06-raiser-boom")
	flowDir := filepath.Join(h.DataDir, "flows", asStr(flow["id"]))
	for _, name := range []string{"request", "response_headers", "response_body.html"} {
		if _, err := os.Stat(filepath.Join(flowDir, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	waitRuleFinding(t, h, asStr(flow["id"]), "disclosure.stack-trace")
	waitRuleFinding(t, h, asStr(flow["id"]), "user.ticket06-sibling")
	for _, f := range h.FindingsFor(asStr(flow["id"])) {
		if f["rule_id"] == "user.ticket06-raiser" {
			t.Fatalf("raising rule recorded a finding: %v", f)
		}
	}
}

func TestRuleToolValidationErrorsVerbatim(t *testing.T) {
	t.Parallel()
	rf := filepath.Join(t.TempDir(), "t06_canary_rule.js")
	writeFile(t, rf, ruleCanary)
	h := Start(t)
	if err := h.CallErr("rule_install", map[string]any{"name": "both", "file": rf, "source": "1"}); !strings.Contains(err, "Provide either file or source, not both") {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_install", map[string]any{"name": "neither"}); !strings.Contains(err, "Provide file <path> or source <js>") {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_install", map[string]any{"name": "missing", "file": filepath.Join(t.TempDir(), "does-not-exist.js")}); !strings.Contains(err, "File not found:") {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_install", map[string]any{"name": "empty", "source": "   "}); !strings.Contains(err, "source is empty") {
		t.Fatalf("error %q", err)
	}
	if err := h.CallErr("rule_remove", map[string]any{"name": "nope"}); !strings.Contains(err, "Rule slot 'nope' not found") {
		t.Fatalf("error %q", err)
	}

	h.Call("rule_install", map[string]any{"name": "taken", "source": ruleCanary})
	if err := h.CallErr("rule_install", map[string]any{"name": "taken", "source": ruleAlt}); !strings.Contains(err, "Rule slot 'taken' already installed. Use force to overwrite.") {
		t.Fatalf("error %q", err)
	}
}

func TestForceOverwriteSwapsTheSlotLive(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, nil, t06Body)
	h.Call("rule_install", map[string]any{"name": "swap", "source": ruleCanary})
	r := asMap(h.Call("rule_install", map[string]any{"name": "swap", "source": ruleAlt, "force": true}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.ticket06-alt"}) {
		t.Fatalf("install %v", r)
	}
	source, err := os.ReadFile(slotPath(h, "swap"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "user.ticket06-alt") {
		t.Fatalf("slot source %q", source)
	}

	ids := map[string]bool{}
	for _, row := range asList(h.Call("rule_list", map[string]any{})) {
		ids[asStr(asMap(row)["id"])] = true
	}
	if !ids["user.ticket06-alt"] || ids["user.ticket06-canary"] {
		t.Fatalf("rule ids %v", ids)
	}

	flow := drive(t, h, fx, "t06-force-swap")
	waitRuleFinding(t, h, asStr(flow["id"]), "user.ticket06-alt")
	for _, f := range h.FindingsFor(asStr(flow["id"])) {
		if f["rule_id"] == "user.ticket06-canary" {
			t.Fatalf("swapped-out rule fired: %v", f)
		}
	}
}

func TestRuleInstallFromFileCopiesListedAssetsOnly(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "t16-dataset-slot")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	ruleFile := filepath.Join(src, "rule.js")
	writeFile(t, ruleFile, ruleCanary)
	writeFile(t, filepath.Join(src, "dataset.json"), `{"t16": true}`)
	writeFile(t, filepath.Join(src, "NOTICE.txt"), "t16 asset")
	writeFile(t, filepath.Join(src, "helper.js"), "// a .js sibling never rides along\n")
	if err := os.Mkdir(filepath.Join(src, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	h := Start(t)
	slotDir := filepath.Dir(slotPath(h, "assets"))
	r := asMap(h.Call("rule_install", map[string]any{"name": "assets", "file": ruleFile}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.ticket06-canary"}) || len(asList(r["assets"])) != 0 {
		t.Fatalf("install %v", r)
	}
	if got, _ := os.ReadDir(slotDir); len(got) != 1 || got[0].Name() != "rule.js" {
		t.Fatalf("unlisted siblings rode along: %v", got)
	}

	r = asMap(h.Call("rule_install", map[string]any{"name": "assets", "file": ruleFile, "force": true, "assets": []string{"dataset.json", "./NOTICE.txt", "dataset.json"}}))
	if !reflect.DeepEqual(asList(r["assets"]), []any{"dataset.json", "NOTICE.txt"}) {
		t.Fatalf("assets %v", r["assets"])
	}
	if got := readFileT(t, filepath.Join(slotDir, "dataset.json")); got != `{"t16": true}` {
		t.Fatalf("dataset.json %q", got)
	}
	if !fileExists(filepath.Join(slotDir, "NOTICE.txt")) {
		t.Fatal("NOTICE.txt not copied")
	}
	if fileExists(filepath.Join(slotDir, "helper.js")) || isDir(filepath.Join(slotDir, "subdir")) {
		t.Fatal("unlisted files copied")
	}

	plain := filepath.Join(t.TempDir(), "t16-plain.js")
	writeFile(t, plain, ruleAlt)
	r2 := asMap(h.Call("rule_install", map[string]any{"name": "assets", "file": plain, "force": true}))
	if len(asList(r2["assets"])) != 0 {
		t.Fatalf("assets %v", r2["assets"])
	}
	if fileExists(filepath.Join(slotDir, "dataset.json")) || fileExists(filepath.Join(slotDir, "NOTICE.txt")) {
		t.Fatal("stale assets survived the swap")
	}
	if !strings.Contains(readFileT(t, slotPath(h, "assets")), "user.ticket06-alt") {
		t.Fatal("slot not swapped")
	}

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"name": "bad", "file": ruleFile, "assets": []string{"nope.json"}}, "asset 'nope.json' not found next to"},
		{map[string]any{"name": "bad", "file": ruleFile, "assets": []string{"../secret"}}, "asset '../secret' must be a relative path inside the rule file's directory"},
		{map[string]any{"name": "bad", "file": ruleFile, "assets": []string{"subdir"}}, "asset 'subdir' not found next to"},
		{map[string]any{"name": "bad", "source": ruleCanary, "assets": []string{"dataset.json"}}, "assets needs file=<path>"},
	} {
		if got := h.CallErr("rule_install", c.args); !strings.Contains(got, c.want) {
			t.Fatalf("rule_install %v: %q, want %q", c.args, got, c.want)
		}
	}
	if fileExists(slotPath(h, "bad")) {
		t.Fatal("a rejected install reached disk")
	}

	reader := filepath.Join(src, "reader.js")
	writeFile(t, reader, "const DATA = read_dataset(\"dataset.json\");\n"+ruleCanary)
	if got := h.CallErr("rule_install", map[string]any{"name": "bad", "file": reader}); !strings.Contains(got, "reads dataset 'dataset.json' at load; list 'dataset.json' in assets") {
		t.Fatalf("unlisted load-time dataset: %q", got)
	}
	if fileExists(slotPath(h, "bad")) {
		t.Fatal("a rejected install reached disk")
	}
	r3 := asMap(h.Call("rule_install", map[string]any{"name": "bad", "file": reader, "assets": []string{"dataset.json"}}))
	if !reflect.DeepEqual(asList(r3["assets"]), []any{"dataset.json"}) || !fileExists(filepath.Join(filepath.Dir(slotPath(h, "bad")), "dataset.json")) {
		t.Fatalf("listed load-time dataset %v", r3)
	}
}

func readFileT(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEmptyBootScansNothingAndCapturesFine(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace, "index.html"}, "")
	if rows := asList(h.Call("rule_list", map[string]any{})); len(rows) != 0 {
		t.Fatalf("rules on an empty boot: %v", rows)
	}

	proxy := h.ProxyURL()
	if got := scanCurlStatus(t, fx.Base()+"/index.html?marker=t16-empty-clean", proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	clean := h.WaitFlow("t16-empty-clean")
	if clean["error"] != nil {
		t.Fatalf("clean flow %v", clean)
	}

	if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker=t16-empty-match", proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	match := h.WaitFlow("t16-empty-match")
	if match["body_file"] == nil {
		t.Fatalf("flow %v", match)
	}

	e2efix.Curl(t, "http://127.0.0.1:9/?marker=t16-empty-err", proxy, "-o", "/dev/null")
	errFlow := h.WaitFlow("t16-empty-err")
	if asStr(errFlow["error"]) == "" {
		t.Fatalf("error flow %v", errFlow)
	}

	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(h.DataDir, "scanner")); err == nil {
		t.Fatal("empty boot must not write a findings index")
	}
	for _, id := range []string{asStr(clean["id"]), asStr(match["id"]), asStr(errFlow["id"])} {
		if got := h.FindingsFor(id); len(got) != 0 {
			t.Fatalf("flow %s: findings %v", id, got)
		}
	}
	if rows := asList(h.Call("rule_list", map[string]any{})); len(rows) != 0 {
		t.Fatalf("rules after capture: %v", rows)
	}
}

func TestPackageShipsNoRulesOrDatasets(t *testing.T) {
	t.Parallel()
	root, _ := filepath.Abs(filepath.Join("..", "..", "internal"))
	entries, err := os.ReadDir(filepath.Join(root, "scanner"))
	if err != nil {
		t.Fatalf("scanner package: %v", err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	if names["builtins"] {
		t.Fatal("no builtin rule modules may ship")
	}
	if names["data"] {
		t.Fatal("no rule datasets may ship")
	}
	for _, pkg := range []string{"scanner", "rules"} {
		err := filepath.WalkDir(filepath.Join(root, pkg), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			if d.IsDir() || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			if strings.HasSuffix(path, ".json") {
				t.Errorf("dataset ships inside the package: %s", path)
			}
			if strings.HasSuffix(path, ".go") && strings.Contains(readFileT(t, path), "//go:embed") {
				t.Errorf("%s embeds resources", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if !fileExists(filepath.Join(e2efix.FixturesDir(), "rules", "retirejs", "jsrepository.json")) {
		t.Fatal("retire.js fixture dataset missing")
	}
}

func TestSlotsPersistAndLoadOnNextBootBadSlotSkipped(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	cfgHome := e2efix.TempConfigHome(t)
	first := StartOn(t, dataDir, cfgHome)
	first.Call("rule_install", map[string]any{"name": "keeper", "source": ruleCanary})
	if !fileExists(slotPath(first, "keeper")) {
		t.Fatal("slot file missing")
	}
	first.Shutdown()

	broken := filepath.Join(cfgHome, "rules", "broken", "rule.js")
	if err := os.MkdirAll(filepath.Dir(broken), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, broken, ruleBroken)

	h := StartOn(t, dataDir, cfgHome)
	fx := e2efix.FixtureSite(t, nil, t06Body)
	var failed []map[string]any
	for _, row := range asList(h.Call("rule_list", map[string]any{})) {
		if asMap(row)["state"] == "failed" {
			failed = append(failed, asMap(row))
		}
	}
	if len(failed) != 1 {
		t.Fatalf("failed rows %v", failed)
	}
	if failed[0]["slot"] != "broken" || failed[0]["scope"] != "global" || !strings.Contains(asStr(failed[0]["error"]), "SyntaxError") {
		t.Fatalf("failed row %v", failed[0])
	}

	keeper := ruleRow("keeper", "user.ticket06-canary", "medium", "project", "active", nil)
	for _, row := range asList(h.Call("rule_list", map[string]any{})) {
		if asMap(row)["id"] == "user.ticket06-canary" && !reflect.DeepEqual(row, keeper) {
			t.Fatalf("keeper row %v", row)
		}
	}

	flow := drive(t, h, fx, "t06-boot-restored")
	finding := waitRuleFinding(t, h, asStr(flow["id"]), "user.ticket06-canary")
	if finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
}

const (
	jsSessionParam  = "jsessionid=t03-nav-session"
	jsPasswordParam = "pwd=t03-nav-password"
)

func drainedSilent(t *testing.T, h *Harness, fx *e2efix.Server, marker string, flowIDs ...string) {
	t.Helper()
	proxy := h.ProxyURL()
	e2efix.Curl(t, fx.Base()+"/"+fxStackTrace+"?marker="+marker, proxy, "-o", "/dev/null")
	probe := h.WaitFlow(marker)
	h.WaitFinding(asStr(probe["id"]))
	for _, id := range flowIDs {
		if got := h.FindingsFor(id); len(got) != 0 {
			t.Fatalf("flow %s: unexpected findings %v", id, got)
		}
	}
}

func TestBrowserSessionAndPasswordParamsInURLLandFindings(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	h.SeedSlot("request")
	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, fx.Base()+"/?marker=t03-nav&"+jsSessionParam+"&"+jsPasswordParam)
	flow := h.WaitFlow("t03-nav")
	if flow["browser_id"] == nil {
		t.Fatalf("flow %v", flow)
	}

	token := waitRuleFinding(t, h, asStr(flow["id"]), "request.session-token-in-url")
	if token["severity"] != "medium" || token["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", token)
	}
	ev := findingEvidence(t, token, 0)
	if ev["where"] != "request_query" || !strings.HasPrefix(asStr(ev["detail"]), "jsessionid=") {
		t.Fatalf("evidence %v", ev)
	}
	isIntOffset(t, ev)

	pw := waitRuleFinding(t, h, asStr(flow["id"]), "request.password-in-url")
	if pw["severity"] != "medium" {
		t.Fatalf("finding %v", pw)
	}
	if ev := findingEvidence(t, pw, 0); ev["where"] != "request_query" || !strings.HasPrefix(asStr(ev["detail"]), "pwd=") {
		t.Fatalf("evidence %v", ev)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestRequestSendProbeIsInvisibleToRequestRules(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace, "index.html"}, "")
	h.SeedSlot("disclosure")
	h.SeedSlot("request")
	h.Call("request_new", map[string]any{"name": "t03-probe", "host": "127.0.0.1", "protocol": "http", "port": fx.Port})
	h.WriteRequest("t03-probe", []byte(fmt.Sprintf(
		"GET %s/?marker=t03-probe&%s&%s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nAuthorization: Bearer t03-probe-creds\r\nConnection: close\r\n\r\n",
		fx.Path, jsSessionParam, jsPasswordParam, fx.Port)))
	rec := asMap(h.Call("request_send", map[string]any{"name": "t03-probe", "timeout": 10}))
	if rec["browser_id"] != nil {
		t.Fatalf("probe attributed to a browser: %v", rec)
	}

	drainedSilent(t, h, fx, "t03-probe-settle", asStr(rec["id"]))
}

func TestBrowserCleartextAuthorizationHTTPOnly(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace, "index.html"}, "")
	dyn := e2efix.DynServer(t)
	h.SeedSlot("disclosure")
	h.SeedSlot("request")
	bid, tid := h.OpenBrowser(fx.Base() + "/")

	status := h.Eval(bid, tid, "fetch('?marker=t03-auth-http', {headers: {Authorization: 'Bearer t03-http'}}).then(r => r.status)")
	if status != "200" {
		t.Fatalf("eval %q", status)
	}
	httpFlow := h.WaitFlow("t03-auth-http")
	if httpFlow["scheme"] != "http" || httpFlow["browser_id"] == nil {
		t.Fatalf("flow %v", httpFlow)
	}

	finding := waitRuleFinding(t, h, asStr(httpFlow["id"]), "request.cleartext-authorization")
	if finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
	ev := findingEvidence(t, finding, 0)
	if ev["where"] != "request_headers" || !strings.HasPrefix(asStr(ev["detail"]), "Authorization:") {
		t.Fatalf("evidence %v", ev)
	}

	h.Navigate(bid, tid, dyn.TLSBase()+"/")
	status = h.Eval(bid, tid, "fetch('?marker=t03-auth-https', {headers: {Authorization: 'Bearer t03-https'}}).then(r => r.status)")
	if status != "200" {
		t.Fatalf("eval %q", status)
	}
	httpsFlow := h.WaitFlow("t03-auth-https")
	if httpsFlow["scheme"] != "https" || httpsFlow["browser_id"] == nil {
		t.Fatalf("flow %v", httpsFlow)
	}

	e2efix.Curl(t, fx.Base()+"/?marker=t03-auth-curl", h.ProxyURL(), "-H", "Authorization: Bearer t03-curl", "-o", "/dev/null")
	curlFlow := h.WaitFlow("t03-auth-curl")
	if curlFlow["browser_id"] != nil {
		t.Fatalf("curl flow attributed to a browser: %v", curlFlow)
	}

	drainedSilent(t, h, fx, "t03-auth-settle", asStr(httpsFlow["id"]), asStr(curlFlow["id"]))
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestBrowserXdebugSessionStartParamLandsFinding(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace, "index.html"}, "")
	h.SeedSlot("cookies")
	h.SeedSlot("disclosure")
	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, fx.Base()+"/?marker=t03-xdebug&XDEBUG_SESSION_START=t03")
	flow := h.WaitFlow("t03-xdebug")
	if flow["browser_id"] == nil {
		t.Fatalf("flow %v", flow)
	}

	finding := waitRuleFinding(t, h, asStr(flow["id"]), "cookie.xdebug-session")
	if finding["severity"] != "high" {
		t.Fatalf("finding %v", finding)
	}
	ev := findingEvidence(t, finding, 0)
	if ev["where"] != "request_query" || !strings.HasPrefix(strings.ToLower(asStr(ev["detail"])), "xdebug_session_start=") {
		t.Fatalf("evidence %v", ev)
	}

	scanCurlStatus(t, fx.Base()+"/?marker=t03-xdebug-curl&XDEBUG_SESSION_START=t03", h.ProxyURL())
	curlFlow := h.WaitFlow("t03-xdebug-curl")
	if curlFlow["browser_id"] != nil {
		t.Fatalf("curl flow attributed to a browser: %v", curlFlow)
	}
	drainedSilent(t, h, fx, "t03-xdebug-settle", asStr(curlFlow["id"]))
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestErrorFlowFromBrowserKeepsRequestRules(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.SeedSlot("request")
	bid, tid := h.OpenBrowser()
	if _, err := h.CallRaw("navigate", map[string]any{
		"browser_id": bid, "tab_id": tid, "url": "http://odda-dead.invalid/?marker=t03-dead&token=t03-dead-token",
	}); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	flow := h.WaitFlow("t03-dead")
	if flow["status_code"] != nil || asStr(flow["error"]) == "" || flow["browser_id"] == nil {
		t.Fatalf("flow %v", flow)
	}

	finding := waitRuleFinding(t, h, asStr(flow["id"]), "request.session-token-in-url")
	if !strings.HasPrefix(asStr(findingEvidence(t, finding, 0)["detail"]), "token=") {
		t.Fatalf("evidence %v", finding["evidence"])
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestSequentialSessionsAreForwardOnly(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	cfgHome := e2efix.TempConfigHome(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace, "index.html"}, "")

	a := StartOn(t, dataDir, cfgHome)
	a.SeedSlot("disclosure")
	proxy := a.ProxyURL()
	if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker=t07-seq-a", proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	flowA := a.WaitFlow("t07-seq-a")
	findingA := a.WaitFinding(asStr(flowA["id"]))
	a.Shutdown()

	if index := findingsIndex(t, dataDir); !reflect.DeepEqual(index, []map[string]any{findingA}) {
		t.Fatalf("index %v", index)
	}

	b := StartOn(t, dataDir, cfgHome)
	proxy = b.ProxyURL()
	if got := scanCurlStatus(t, fx.Base()+"/index.html?marker=t07-seq-b-quiet", proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	quiet := b.WaitFlow("t07-seq-b-quiet")
	if got := scanCurlStatus(t, fx.Base()+"/"+fxStackTrace+"?marker=t07-seq-b-match", proxy); got != "200" {
		t.Fatalf("curl %q", got)
	}
	flowB := b.WaitFlow("t07-seq-b-match")
	findingB := b.WaitFinding(asStr(flowB["id"]))

	if got := b.FindingsFor(asStr(quiet["id"])); len(got) != 0 {
		t.Fatalf("quiet flow findings %v", got)
	}
	if got := b.FindingsFor(asStr(flowA["id"])); !reflect.DeepEqual(got, []map[string]any{findingA}) {
		t.Fatalf("past finding changed: %v", got)
	}

	jsonl := readFileT(t, filepath.Join(dataDir, "flows", "flows.jsonl"))
	if !strings.Contains(jsonl, "t07-seq-a") || !strings.Contains(jsonl, "t07-seq-b-match") {
		t.Fatalf("flows index %q", jsonl)
	}
	if index := findingsIndex(t, dataDir); !reflect.DeepEqual(index, []map[string]any{findingA, findingB}) {
		t.Fatalf("index %v", index)
	}
}

func TestConcurrentSessionsObserveTheirOwnFlowsOnly(t *testing.T) {
	t.Parallel()
	dataDir := filepath.Join(t.TempDir(), ".odda")
	cfgHome := e2efix.TempConfigHome(t)
	fx := e2efix.FixtureSite(t, []string{fxStackTrace, "private-key.html", "aws-key-body.txt"}, "")
	a := StartOn(t, dataDir, cfgHome)
	a.SeedSlot("disclosure")
	b := startSubprocessIn(t, filepath.Dir(dataDir), cfgHome)
	proxyA, proxyB := a.ProxyURL(), b.ProxyURL()
	if proxyA == proxyB {
		t.Fatalf("both sessions share proxy %s", proxyA)
	}

	for _, c := range []struct{ fixture, marker, proxy string }{
		{fxStackTrace, "t07-cc-a1", proxyA}, {fxStackTrace, "t07-cc-b1", proxyB}, {"private-key.html", "t07-cc-a2", proxyA},
	} {
		if got := scanCurlStatus(t, fx.Base()+"/"+c.fixture+"?marker="+c.marker, c.proxy); got != "200" {
			t.Fatalf("curl %q", got)
		}
	}

	flowA1, flowA2 := a.WaitFlow("t07-cc-a1"), a.WaitFlow("t07-cc-a2")
	flowB1 := b.WaitFlow("t07-cc-b1")
	if len(map[string]bool{asStr(flowA1["id"]): true, asStr(flowA2["id"]): true, asStr(flowB1["id"]): true}) != 3 {
		t.Fatalf("flow ids collide: %v %v %v", flowA1["id"], flowA2["id"], flowB1["id"])
	}

	findingA1, findingA2 := a.WaitFinding(asStr(flowA1["id"])), a.WaitFinding(asStr(flowA2["id"]))
	findingB1 := b.WaitFinding(asStr(flowB1["id"]))

	index := findingsIndex(t, a.DataDir)
	pairs := map[string]bool{}
	for _, rec := range index {
		pairs[asStr(rec["rule_id"])+"/"+asStr(rec["flow_id"])] = true
	}
	if len(index) != 3 || len(pairs) != 3 {
		t.Fatalf("index %v", index)
	}
	for _, c := range []struct {
		finding map[string]any
		ruleID  string
		flowID  string
	}{
		{findingA1, "disclosure.stack-trace", asStr(flowA1["id"])},
		{findingA2, "disclosure.private-key", asStr(flowA2["id"])},
		{findingB1, "disclosure.stack-trace", asStr(flowB1["id"])},
	} {
		if c.finding["rule_id"] != c.ruleID || c.finding["flow_id"] != c.flowID || c.finding["severity"] != "high" {
			t.Fatalf("finding %v", c.finding)
		}
	}
	b.Shutdown()

	if got := scanCurlStatus(t, fx.Base()+"/aws-key-body.txt?marker=t07-cc-a3", proxyA); got != "200" {
		t.Fatalf("curl %q", got)
	}
	flowA3 := a.WaitFlow("t07-cc-a3")
	findingA3 := a.WaitFinding(asStr(flowA3["id"]))
	if findingA3["flow_id"] != flowA3["id"] {
		t.Fatalf("finding %v", findingA3)
	}
	index = findingsIndex(t, a.DataDir)
	pairs = map[string]bool{}
	for _, rec := range index {
		pairs[asStr(rec["rule_id"])+"/"+asStr(rec["flow_id"])] = true
	}
	if len(index) != 4 || len(pairs) != 4 {
		t.Fatalf("index %v", index)
	}
}

const holdScan = 300 * time.Millisecond

func TestDrainKeepsLoopLiveAndOrderedDuringSlowScans(t *testing.T) {
	t.Parallel()
	dataDir := filepath.Join(t.TempDir(), ".odda")
	s := scanner.New(dataDir)
	slow := &scanner.Rule{ID: "test.slow-scan", Severity: scanner.Info, Title: "Slow scan", Scan: func(view *scanner.FlowView, _ [][]scanner.Span) ([]scanner.Finding, error) {
		time.Sleep(holdScan)
		return []scanner.Finding{{RuleID: "test.slow-scan", FlowID: view.RawRecord().ID, Severity: scanner.Info, Title: "Slow scan",
			Evidence: []scanner.Evidence{{Where: "response_body", Offset: 0, Detail: "slow"}}}}, nil
	}}
	if err := s.Register(slow); err != nil {
		t.Fatal(err)
	}
	stop := startScanner(s)

	hb := startHeartbeat(5 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	s.Observe(storedFlow(t, dataDir, "00001", []byte("payload-00001"), storedFlowOpts{}))
	s.Observe(storedFlow(t, dataDir, "00002", []byte("payload-00002"), storedFlowOpts{}))

	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	beats := hb.finish()
	stop()

	index := findingsIndex(t, dataDir)
	if len(index) != 2 || asStr(index[0]["flow_id"]) != "00001" || asStr(index[1]["flow_id"]) != "00002" {
		t.Fatalf("index %v", index)
	}
	for _, rec := range index {
		if rec["rule_id"] != "test.slow-scan" {
			t.Fatalf("index %v", index)
		}
	}
	var gaps []time.Duration
	for i := 1; i < len(beats); i++ {
		gaps = append(gaps, beats[i].at.Sub(beats[i-1].at))
	}
	if len(gaps) == 0 {
		t.Fatal("heartbeat never beat")
	}
	if max := maxGap(gaps); max >= holdScan/2 {
		t.Fatalf("loop stalled %s during drain", max)
	}
}

func TestLiteralGateNeverSuppressesAMatch(t *testing.T) {
	t.Parallel()
	var pats []*scanner.Pattern
	for _, p := range ruleByID(t, allSlotRules(t), "js.outdated-library").Compiled.BodyCorpus {
		pats = append(pats, p)
	}
	for _, r := range allSlotRules(t) {
		pats = append(pats, r.Compiled.Body...)
		pats = append(pats, r.Compiled.Headers...)
	}

	alphabet := []rune("ab(){}[]<>=:./*_- \n\"'0159azAZAPIkeyhttpsrcİıſKẞß")
	texts := []string{
		`x mustache.version = "2.5.0"`,
		"/*! jQuery v3.1.1 */",
		"/* PDFObject v2.1.1 */",
		"Traceback (most recent call last): boom",
		"AKIAIOSFODNN7EXAMPLE",
		`api_key = "sk_live_abcdefghijklmnop"`,
		"https://cdn.polyfill.io/v3/polyfill.min.js",
		"<Error><Code>NoSuchBucket</Code></Error>",
		"// PDFObject v1.2.3",
		"telerik.web.ui.webresource.axd?version=2017.2.503",
		"TeLeRiK.WEB.UI.WebResource.axd ... VeRsIoN=2013.2.717",
		`<ScRiPt defer src="https://cdn.polyfill.io/v3/x.js"></script>`,
		"<CoDe>  NoSuchBucket </CoDe> .. <BucketName>dangling",
	}
	rng := rand.New(rand.NewPCG(20261007, 20261007))
	fragment := regexp.MustCompile(`[A-Za-z0-9_.:/\-]{3,}`)
	for range 2500 {
		text := make([]rune, rng.IntN(86)+5)
		for i := range text {
			text[i] = alphabet[rng.IntN(len(alphabet))]
		}
		if rng.Float64() < 0.6 {
			fragments := fragment.FindAllString(pats[rng.IntN(len(pats))].Source, -1)
			if len(fragments) > 0 {
				cut := rng.IntN(len(text) + 1)
				text = append(append(text[:cut:cut], []rune(fragments[rng.IntN(len(fragments))])...), text[cut:]...)
			}
		}
		texts = append(texts, string(text))
	}

	for _, text := range texts {
		for _, p := range pats {
			spans, err := p.FindAll(text)
			if err != nil {
				t.Fatalf("pattern %q vs %q: %v", p.Source, text, err)
			}
			if len(spans) > 0 && !p.PassesGates(text) {
				t.Fatalf("gate suppressed a match: %q vs %q", p.Source, text)
			}
		}
	}
}

func TestCIGateFoldSweepPinsTheSoundnessEdge(t *testing.T) {
	t.Parallel()
	letters := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	pats := make(map[rune]*scanner.Pattern)
	for _, letter := range letters {
		p, err := scanner.CompilePattern("(?i)" + string(letter))
		if err != nil {
			t.Fatal(err)
		}
		pats[letter] = p
	}
	for _, span := range [][2]int{{0, 0x600}, {0x1E00, 0x2200}} {
		for code := span[0]; code < span[1]; code++ {
			char := string(rune(code))
			for _, letter := range letters {
				m, err := pats[letter].Search(char)
				if err != nil {
					t.Fatal(err)
				}
				if m != nil && !pats[letter].PassesGates(char) {
					t.Fatalf("gate suppressed a case-fold match: %U vs (?i)%c", code, letter)
				}
			}
		}
	}
}

func bigJsBody() []byte {
	chunk := "var a=1;function f(){return a+1;}\n"
	return []byte(strings.Repeat(chunk, 10*1024*1024/len(chunk)))
}

var smallTraceBody = []byte("Traceback (most recent call last):\n  File \"app.py\", line 1\nboom\n")

func TestMultiMbJsScanKeepsEventLoopLive(t *testing.T) {
	t.Parallel()
	dataDir := filepath.Join(t.TempDir(), ".odda")
	s := scanner.New(dataDir)
	if err := s.Register(allSlotRules(t)...); err != nil {
		t.Fatal(err)
	}
	stop := startScanner(s)

	hb := startHeartbeat(5 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	windowStart := time.Now()
	s.Observe(storedFlow(t, dataDir, "bigjs01", bigJsBody(), storedFlowOpts{contentType: "application/javascript"}))
	s.Observe(storedFlow(t, dataDir, "trace02", smallTraceBody, storedFlowOpts{}))
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	windowEnd := time.Now()
	time.Sleep(50 * time.Millisecond)

	beats := hb.finish()
	stop()

	index := findingsIndex(t, dataDir)
	if len(index) != 1 || index[0]["rule_id"] != "disclosure.stack-trace" || index[0]["flow_id"] != "trace02" {
		t.Fatalf("index %v", index)
	}

	gaps := windowGaps(beats, windowStart, windowEnd)
	if len(gaps) == 0 {
		t.Fatal("heartbeat never beat during the scan window")
	}
	if max := maxGap(gaps); max >= 600*time.Millisecond {
		t.Fatalf("loop stalled %s during the drain", max)
	}
}

func TestMultiMbEngineBodyScanKeepsLoopAtMillisecondCadence(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), ".odda")
	all := allSlotRules(t)
	var declarative []*scanner.Rule
	for _, r := range all {
		if r.Scan == nil {
			declarative = append(declarative, r)
		}
	}
	if len(declarative) >= len(all) {
		t.Fatal("dataset override must exist")
	}
	s := scanner.New(dataDir)
	if err := s.Register(declarative...); err != nil {
		t.Fatal(err)
	}
	stop := startScanner(s)

	hb := startHeartbeat(2 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	windowStart := time.Now()
	s.Observe(storedFlow(t, dataDir, "bigjs01", bigJsBody(), storedFlowOpts{contentType: "application/javascript"}))
	s.Observe(storedFlow(t, dataDir, "trace02", smallTraceBody, storedFlowOpts{}))
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") > 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	windowEnd := time.Now()
	time.Sleep(50 * time.Millisecond)

	beats := hb.finish()
	stop()

	index := findingsIndex(t, dataDir)
	if len(index) != 1 || index[0]["rule_id"] != "disclosure.stack-trace" || index[0]["flow_id"] != "trace02" {
		t.Fatalf("index %v", index)
	}

	gaps := windowGaps(beats, windowStart, windowEnd)
	if len(gaps) == 0 {
		t.Fatal("heartbeat never beat during the scan window")
	}
	if max := maxGap(gaps); max >= 15*time.Millisecond {
		t.Fatalf("loop stalled %s during the drain", max)
	}
}

func TestMidSessionRuleInstallKeepsLoopLive(t *testing.T) {
	t.Parallel()
	h := Start(t)

	hb := startHeartbeat(5 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	windowStart := time.Now()
	installed := asMap(h.Call("rule_install", map[string]any{"name": "retirejs", "file": fixtureSlotFile("retirejs"), "assets": slotAssets(fixtureSlotFile("retirejs"))}))
	windowEnd := time.Now()
	time.Sleep(50 * time.Millisecond)

	beats := hb.finish()

	if !reflect.DeepEqual(asList(installed["rules"]), []any{"js.outdated-library"}) {
		t.Fatalf("install %v", installed)
	}
	listed := false
	for _, row := range asList(h.Call("rule_list", map[string]any{})) {
		listed = listed || asMap(row)["id"] == "js.outdated-library"
	}
	if !listed {
		t.Fatal("installed rule not listed")
	}

	gaps := windowGaps(beats, windowStart, windowEnd)
	if len(gaps) == 0 {
		t.Fatal("heartbeat never beat during the install window")
	}
	if max := maxGap(gaps); max >= 150*time.Millisecond {
		t.Fatalf("loop stalled %s during install", max)
	}
}

func expectedBodyFinding(t *testing.T, rule *scanner.Rule, flowID, body string) map[string]any {
	t.Helper()
	var evidence []any
	for _, p := range rule.Compiled.Body {
		spans, err := p.FindAll(body)
		if err != nil {
			t.Fatalf("%s: %v", rule.ID, err)
		}
		for _, span := range spans {
			evidence = append(evidence, map[string]any{"where": "response_body", "offset": float64(span.Start), "detail": clipRunes(runeSpan(body, span.Start, span.End), 200)})
		}
	}
	if evidence == nil {
		return nil
	}
	var refs []any
	for _, r := range rule.Refs {
		refs = append(refs, r)
	}
	return map[string]any{"rule_id": rule.ID, "flow_id": flowID, "host": "fixture.local", "path": "/" + flowID + ".txt", "severity": string(rule.Severity), "title": rule.Title, "evidence": evidence, "refs": refs}
}
func runeSpan(text string, start, end int) string {
	lo, hi, n := -1, -1, 0
	for i := range text {
		if n == start {
			lo = i
		}
		if n == end {
			hi = i
			break
		}
		n++
	}
	if lo < 0 {
		lo = len(text)
	}
	if hi < 0 {
		hi = len(text)
	}
	return text[lo:hi]
}

func clipRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func TestEngineBodyStageRecordsMatchStdlibFinditer(t *testing.T) {
	t.Parallel()
	rules := allSlotRules(t)
	body := "Traceback (most recent call last):\n" +
		"  File \"/app/a.py\", line 1, in <module>\n" +
		"Traceback (most recent call last):\n" +
		"#0 /var/www/html/index.php(23): handler()\n" +
		"api_key = \"sk_live_abcdefghijklmnop\"\n" +
		"Sorry, this shop is currently unavailable\n" +
		"# HELP prometheus_build_info 1\n" +
		"# TYPE prometheus_build_info gauge\n" +
		"<Code>NoSuchBucket</Code> filler text <BucketName>dangling-bucket\n"
	dataDir := filepath.Join(t.TempDir(), ".odda")
	s := scanner.New(dataDir)
	if err := s.Register(rules...); err != nil {
		t.Fatal(err)
	}
	stop := startScanner(s)
	s.Observe(storedFlow(t, dataDir, "00001", []byte(body), storedFlowOpts{contentType: "text/html"}))
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") >= 5 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	stop()

	expected := map[string]map[string]any{}
	for _, rule := range rules {
		if want := expectedBodyFinding(t, rule, "00001", body); want != nil {
			expected[rule.ID] = want
		}
	}
	ids := make([]string, 0, len(expected))
	for id := range expected {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if !reflect.DeepEqual(ids, []string{"disclosure.frontend-secret", "disclosure.stack-trace", "exposure.prometheus-metrics", "takeover.s3-nosuchbucket", "takeover.shopify"}) {
		t.Fatalf("expected rules %v", ids)
	}

	index := findingsIndex(t, dataDir)
	seen := map[string]bool{}
	for _, rec := range index {
		seen[asStr(rec["rule_id"])] = true
	}
	if len(seen) != len(expected) {
		t.Fatalf("index %v", index)
	}
	for _, rec := range index {
		if want, ok := expected[asStr(rec["rule_id"])]; !ok || !reflect.DeepEqual(rec, want) {
			t.Fatalf("%s: record %v\nwant %v", rec["rule_id"], rec, want)
		}
	}
}

func TestArrivalEpochNeverMatchesRetroactively(t *testing.T) {
	t.Parallel()
	dataDir := filepath.Join(t.TempDir(), ".odda")
	body := []byte("pre ticket12-engine-canary-7 mid post\n")
	canary := &scanner.Rule{ID: "user.ticket12-canary", Severity: scanner.Low, Title: "Ticket 12 canary marker disclosed", Body: []string{"ticket12-engine-canary-[0-9]+"}}
	s := scanner.New(dataDir)
	s.Observe(storedFlow(t, dataDir, "00001", body, storedFlowOpts{}))
	if err := s.Register(canary); err != nil {
		t.Fatal(err)
	}
	s.Observe(storedFlow(t, dataDir, "00002", body, storedFlowOpts{}))
	s.Deregister("user.ticket12-canary")
	s.Observe(storedFlow(t, dataDir, "00003", body, storedFlowOpts{}))
	stop := startScanner(s)
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	stop()

	index := findingsIndex(t, dataDir)
	if len(index) != 1 || index[0]["rule_id"] != "user.ticket12-canary" || index[0]["flow_id"] != "00002" {
		t.Fatalf("index %v", index)
	}
	if detail := asStr(findingEvidence(t, index[0], 0)["detail"]); detail != "ticket12-engine-canary-7" {
		t.Fatalf("evidence %v", index[0]["evidence"])
	}
}

var t13HitBody = "# HELP go_goroutines Number of goroutines\n" +
	"# TYPE go_goroutines gauge\n" +
	"config = dict(api_key = \"sk_live_abcdefghijklmnop\")\n" +
	"<script defer src=\"https://cdn.bootcdn.net.example.com/x.js\"></script>\n" +
	"<script defer src=\"https://cdn.bootcss.com/x.js\"></script>\n"

var t13RefusedSources = []string{
	`(?m)^# HELP ((?:prometheus|go|process)_[a-zA-Z0-9_:]+)[^\r\n]*\r?\n# TYPE \1 (?:counter|gauge|histogram|summary)\b`,
	`\b(?:api[_-]?key|secret|token|password)\s*[:=]\s*(["'])[A-Za-z0-9+/=_.\-]{4,32}\1`,
	`(?i)<script\b[^>]{0,40}\ssrc\s*=\s*["'][^"']*(?<![\w-])(?:polyfill\.io|bootcdn\.net|bootcss\.com)(?![\w.-])[^"']*["']`,
}

func TestConfirmationRunsOnlyOnApproximationHitBodies(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.Call("rule_install", map[string]any{"name": "refused", "source": refusedRuleSource()})
	hit := e2efix.FixtureSite(t, nil, t13HitBody)
	miss := e2efix.FixtureSite(t, nil, "plain ascii payload with nothing exotic in it\n")
	proxy := h.ProxyURL()
	hitFlow := scannerFetch(t, h, proxy, hit.Base()+"/?marker=t13-hit", "t13-hit")
	missFlow := scannerFetch(t, h, proxy, miss.Base()+"/?marker=t13-miss", "t13-miss")

	finding := h.WaitFinding(asStr(hitFlow["id"]))
	var evidence []any
	for _, src := range t13RefusedSources {
		p, err := scanner.CompileMultiline(src)
		if err != nil {
			t.Fatal(err)
		}
		spans, err := p.FindAll(t13HitBody)
		if err != nil {
			t.Fatal(err)
		}
		for _, span := range spans {
			evidence = append(evidence, map[string]any{"where": "response_body", "offset": float64(span.Start), "detail": clipRunes(runeSpan(t13HitBody, span.Start, span.End), 200)})
		}
	}
	want := map[string]any{"rule_id": "user.ticket13-refused", "flow_id": hitFlow["id"], "host": hitFlow["host"], "path": hitFlow["path"], "severity": "low", "title": "Ticket 13 refusal families", "evidence": evidence, "refs": []any{}}
	if !reflect.DeepEqual(finding, want) {
		t.Fatalf("finding %v\nwant %v", finding, want)
	}
	time.Sleep(500 * time.Millisecond)
	if got := h.FindingsFor(asStr(hitFlow["id"])); len(got) != 1 {
		t.Fatalf("hit flow findings %v", got)
	}
	if got := h.FindingsFor(asStr(missFlow["id"])); len(got) != 0 {
		t.Fatalf("miss flow findings %v", got)
	}
}

func refusedRuleSource() string {
	var b strings.Builder
	b.WriteString("const RULES = [\n  {\n    id: \"user.ticket13-refused\",\n    severity: Severity.LOW,\n    title: \"Ticket 13 refusal families\",\n    body_patterns: [\n")
	for _, src := range t13RefusedSources {
		b.WriteString("      " + strconv.Quote(src) + ",\n")
	}
	b.WriteString("    ],\n  },\n];\n")
	return b.String()
}

func TestConfirmationOverMultiMbBodyKeepsResidualCeiling(t *testing.T) {
	t.Parallel()
	dataDir := filepath.Join(t.TempDir(), ".odda")
	noise := "var a=1;function f(){return a+1;}\n"
	unit := strings.Repeat(noise, 96) + "# HELP go_noise metric documentation line\n" + "# TYPE other_family counter\n"
	var blocks []string
	count := 10 * 1024 * 1024 / len(unit)
	for i := range count {
		blocks = append(blocks, unit)
		if i%32 == 31 {
			blocks = append(blocks, "<script defer src=\"https://cdn.bootcdn.net.example.com/x.js\"></script>\n")
		}
	}
	bigBody := strings.Join(blocks, "") +
		"# HELP process_open_fds FD usage\n" +
		"# TYPE process_open_fds gauge\n" +
		"<script defer src=\"https://cdn.bootcss.com/x.js\"></script>\n"
	smallBody := "# HELP prometheus_tsdb_head_series Total head series\n" + "# TYPE prometheus_tsdb_head_series gauge\n"
	big := storedFlow(t, dataDir, "bigjs01", []byte(bigBody), storedFlowOpts{contentType: "text/plain"})
	small := storedFlow(t, dataDir, "prom02", []byte(smallBody), storedFlowOpts{contentType: "text/plain"})
	s := scanner.New(dataDir)
	if err := s.Register(append(slotRules(t, "supplychain"), slotRules(t, "fingerprints")...)...); err != nil {
		t.Fatal(err)
	}
	stop := startScanner(s)

	hb := startHeartbeat(5 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	windowStart := time.Now()
	s.Observe(big)
	s.Observe(small)
	path := filepath.Join(dataDir, "scanner", "findings.jsonl")
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	windowEnd := time.Now()
	time.Sleep(50 * time.Millisecond)

	beats := hb.finish()
	stop()

	index := findingsIndex(t, dataDir)
	var order []string
	for _, rec := range index {
		order = append(order, asStr(rec["rule_id"])+"/"+asStr(rec["flow_id"]))
	}
	if !reflect.DeepEqual(order, []string{"js.malicious-cdn-import/bigjs01", "exposure.prometheus-metrics/bigjs01", "exposure.prometheus-metrics/prom02"}) {
		t.Fatalf("index %v", index)
	}
	for i, want := range []string{"<script", "# HELP process_open_fds", "# HELP prometheus_tsdb"} {
		if d := asStr(findingEvidence(t, index[i], 0)["detail"]); !strings.HasPrefix(d, want) {
			t.Fatalf("index[%d] evidence %q lacks %q", i, d, want)
		}
	}

	gaps := windowGaps(beats, windowStart, windowEnd)
	if len(gaps) == 0 {
		t.Fatal("heartbeat never beat during the scan window")
	}
	if max := maxGap(gaps); max >= 600*time.Millisecond {
		t.Fatalf("loop stalled %s during the drain", max)
	}
}

func TestConfigHomeResolverHonorsOverrideAndKeepsDefaultPaths(t *testing.T) {
	prev, had := os.LookupEnv(paths.ConfigHomeEnv)
	os.Unsetenv(paths.ConfigHomeEnv)
	t.Cleanup(func() {
		if had {
			os.Setenv(paths.ConfigHomeEnv, prev)
		}
	})
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	defaultHome := filepath.Join(home, ".config", "odda")
	if paths.ConfigHome() != defaultHome || paths.BaseProfileDir() != filepath.Join(defaultHome, "chrome-profile") || paths.GlobalRulesDir() != filepath.Join(defaultHome, "rules") {
		t.Fatalf("default paths %q %q %q", paths.ConfigHome(), paths.BaseProfileDir(), paths.GlobalRulesDir())
	}

	override := filepath.Join(t.TempDir(), "t15-redirected-home")
	t.Setenv(paths.ConfigHomeEnv, override)
	if paths.ConfigHome() != override || paths.BaseProfileDir() != filepath.Join(override, "chrome-profile") || paths.GlobalRulesDir() != filepath.Join(override, "rules") {
		t.Fatalf("override paths %q %q %q", paths.ConfigHome(), paths.BaseProfileDir(), paths.GlobalRulesDir())
	}
}

func TestRuleSlotsAreProjectScopedWithASharedGlobalTree(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	projectA, projectB := filepath.Join(tmp, "project-a"), filepath.Join(tmp, "project-b")
	for _, p := range []string{projectA, projectB} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfgHome := e2efix.TempConfigHome(t)

	fx := e2efix.FixtureSite(t, nil, t06Body)
	a := startSubprocessIn(t, projectA, cfgHome)
	pre := drive(t, a, fx, "t15-pre-install")
	r := asMap(a.Call("rule_install", map[string]any{"name": "local", "source": ruleCanary}))
	if !reflect.DeepEqual(asList(r["rules"]), []any{"user.ticket06-canary"}) {
		t.Fatalf("install %v", r)
	}
	if !fileExists(filepath.Join(projectA, ".odda", "rules", "local", "rule.js")) {
		t.Fatal("project slot not written")
	}
	if fileExists(filepath.Join(cfgHome, "rules", "local")) {
		t.Fatal("project install leaked into the global tree")
	}

	post := drive(t, a, fx, "t15-post-install")
	waitRuleFinding(t, a, asStr(post["id"]), "user.ticket06-canary")
	for _, f := range a.FindingsFor(asStr(pre["id"])) {
		if f["rule_id"] == "user.ticket06-canary" {
			t.Fatalf("rule applied retroactively: %v", f)
		}
	}
	a.Shutdown()

	curated := filepath.Join(cfgHome, "rules", "curated")
	if err := os.MkdirAll(curated, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(curated, "rule.js"), ruleAlt)

	b := startSubprocessIn(t, projectB, cfgHome)
	byID := map[string]map[string]any{}
	for _, row := range asList(b.Call("rule_list", map[string]any{})) {
		byID[asStr(asMap(row)["id"])] = asMap(row)
	}
	if _, ok := byID["user.ticket06-canary"]; ok {
		t.Fatalf("project-a slot visible in project-b: %v", byID)
	}
	if isDir(filepath.Join(projectB, ".odda", "rules")) {
		t.Fatal("project-b rules dir created by a global slot")
	}
	want := ruleRow("curated", "user.ticket06-alt", "low", "global", "active", nil)
	if !reflect.DeepEqual(byID["user.ticket06-alt"], want) {
		t.Fatalf("global row %v", byID["user.ticket06-alt"])
	}

	flow := drive(t, b, fx, "t15-cross-boot")
	finding := waitRuleFinding(t, b, asStr(flow["id"]), "user.ticket06-alt")
	if finding["flow_id"] != flow["id"] {
		t.Fatalf("finding %v", finding)
	}
}

func TestRuleGuideResourceCoversTheAuthoringSurface(t *testing.T) {
	t.Parallel()
	h := Start(t)
	read, err := h.session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://rule/SKILL.md"})
	if err != nil {
		t.Fatalf("rule skill not readable over MCP: %v", err)
	}
	if len(read.Contents) == 0 {
		t.Fatal("rule skill resource empty")
	}
	text := read.Contents[0].Text

	for _, heading := range []string{
		"## Installing rules",
		"## The rule file",
		"## Fields — matchers and gates",
		"## Patterns are host-flavoured, not JS RegExp",
		"## Rule ids are permanent",
		"## The severity scale",
		"## scan() overrides",
		"## FlowView — what a scan() can read",
		"## Worked example — dataset-backed scan()",
		"## Worked example — AST and DOM matchers",
	} {
		if !strings.Contains(text, heading) {
			t.Errorf("guide section missing: %s", heading)
		}
	}

	for _, field := range []string{
		"body_patterns", "header_patterns", "request_query_patterns", "request_header_patterns",
		"schemes", "statuses", "content_types", "browser_only", "request_browser_only",
	} {
		if !strings.Contains(text, field) {
			t.Errorf("rule field not documented: %s", field)
		}
	}

	for _, attr := range []string{
		"record", "request", "request_method", "request_path", "request_query", "request_headers",
		"response_headers", "body", "body_bytes", "content_type", "is_browser",
	} {
		if !strings.Contains(text, attr) {
			t.Errorf("FlowView attribute not documented: %s", attr)
		}
	}

	for _, level := range []string{"info", "low", "medium", "high", "critical"} {
		if !strings.Contains(text, level) {
			t.Errorf("severity level not documented: %s", level)
		}
	}

	for _, want := range []string{"body_patterns: [", "scan(view, bodySpans)", "prefilter", "confirm"} {
		if !strings.Contains(text, want) {
			t.Errorf("guide lacks %q", want)
		}
	}
}

func TestRuleInstallDescriptionIsContractPlusGuidePointer(t *testing.T) {
	t.Parallel()
	h := Start(t)
	tools, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := ""
	for _, tool := range tools.Tools {
		if tool.Name == "rule_install" {
			doc = tool.Description
		}
	}
	if doc == "" {
		t.Fatal("rule_install not listed")
	}
	for _, want := range []string{"skill://rule/SKILL.md", "never retroactively", "assets"} {
		if !strings.Contains(doc, want) {
			t.Errorf("rule_install description lacks %q: %q", want, doc)
		}
	}
	for _, banned := range []string{"RULES = [", "from odda.scanner import"} {
		if strings.Contains(doc, banned) {
			t.Errorf("rule_install description carries authoring text %q", banned)
		}
	}
}
