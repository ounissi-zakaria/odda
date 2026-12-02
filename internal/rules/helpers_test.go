package rules

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/scanner"
)

const (
	fixtureRoot   = "../../tests/e2e/fixtures"
	sentinelID    = "user.zz-sentinel"
	sentinelMark  = "zz-sentinel-marker-5f3a"
	settleTimeout = 60 * time.Second
)

type corpusFlow struct {
	ID             string   `json:"id"`
	Path           string   `json:"path"`
	Fixture        string   `json:"fixture"`
	Body           string   `json:"body"`
	BodyHex        string   `json:"body_hex"`
	ContentType    string   `json:"content_type"`
	Status         *int     `json:"status"`
	Scheme         string   `json:"scheme"`
	Host           string   `json:"host"`
	Port           *int     `json:"port"`
	BrowserID      string   `json:"browser_id"`
	RequestHeaders []string `json:"request_headers"`
	Headers        []string `json:"headers"`
	Pad            int      `json:"pad"`
	NoResponse     bool     `json:"no_response"`
	Error          string   `json:"error"`
}

type corpusDoc struct {
	Slots []string     `json:"slots"`
	Host  string       `json:"host"`
	Port  int          `json:"port"`
	Flows []corpusFlow `json:"flows"`
}

type session struct {
	t            *testing.T
	dataDir      string
	cfgHome      string
	s            *scanner.Scanner
	m            *Manager
	cancel       context.CancelFunc
	done         chan struct{}
	bootFailures []string
}

func startSession(t *testing.T, before ...func(dataDir, cfgHome string)) *session {
	t.Helper()
	dataDir, cfgHome := t.TempDir(), t.TempDir()
	for _, hook := range before {
		hook(dataDir, cfgHome)
	}
	return bootSession(t, dataDir, cfgHome, nil)
}

func bootSession(t *testing.T, dataDir, cfgHome string, before func(dataDir, cfgHome string)) *session {
	t.Helper()
	if before != nil {
		before(dataDir, cfgHome)
	}
	s := scanner.New(dataDir)
	h := &session{t: t, dataDir: dataDir, cfgHome: cfgHome, s: s, m: NewManager(cfgHome, dataDir, s), done: make(chan struct{})}
	h.bootFailures = h.m.RestoreOnBoot()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		defer close(h.done)
		s.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-h.done
		h.m.Close()
	})
	return h
}

func (h *session) install(name, source string) map[string]any {
	h.t.Helper()
	res, err := h.m.Install(name, source, "", nil, "project", false)
	if err != nil {
		h.t.Fatalf("install %s: %v", name, err)
	}
	return res
}

func (h *session) installErr(name, source string) string {
	h.t.Helper()
	_, err := h.m.Install(name, source, "", nil, "project", false)
	if err == nil {
		h.t.Fatalf("install %s: expected an error", name)
	}
	return err.Error()
}

func (h *session) disable(kind, value string) map[string]any {
	h.t.Helper()
	res, err := h.m.Disable(kind, value)
	if err != nil {
		h.t.Fatalf("disable %s %s: %v", kind, value, err)
	}
	return res
}

func (h *session) enable(kind, value string) map[string]any {
	h.t.Helper()
	res, err := h.m.Enable(kind, value)
	if err != nil {
		h.t.Fatalf("enable %s %s: %v", kind, value, err)
	}
	return res
}

func (h *session) rulesFor(id string) []string {
	h.t.Helper()
	for _, row := range h.m.List() {
		if deref(row["id"]) == id {
			return []string{deref(row["scope"]), deref(row["slot"]), deref(row["state"]), deref(row["severity"])}
		}
	}
	return nil
}

func deref(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case *string:
		if s == nil {
			return "<nil>"
		}
		return *s
	}
	return fmt.Sprint(v)
}

func rowsJSON(t *testing.T, rows []map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (h *session) observe(rec flowstore.Record) []map[string]any {
	h.t.Helper()
	before := len(h.findings())
	h.s.Observe(rec)
	h.s.Flush()
	return h.findings()[before:]
}

func (h *session) settle() {
	h.t.Helper()
	h.s.Flush()
}

func (h *session) findings() []map[string]any {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.dataDir, "scanner", "findings.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		h.t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			h.t.Fatalf("findings line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func (h *session) findingLines() []string {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.dataDir, "scanner", "findings.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		h.t.Fatal(err)
	}
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func (h *session) ruleIDs(flowID string) []string {
	h.t.Helper()
	var ids []string
	for _, f := range h.findings() {
		if f["flow_id"] == flowID {
			ids = append(ids, f["rule_id"].(string))
		}
	}
	return ids
}

func (h *session) finding(flowID, ruleID string) map[string]any {
	h.t.Helper()
	for _, f := range h.findings() {
		if f["flow_id"] == flowID && f["rule_id"] == ruleID {
			return f
		}
	}
	return nil
}

type storedOpts struct {
	contentType     string
	status          int
	query           string
	browserID       string
	requestHeaders  []string
	responseHeaders []string
	noRequest       bool
	noResponse      bool
}

func storedFlow(t testing.TB, dataDir, flowID string, body []byte, contentType string, status int, query string, browserID string) flowstore.Record {
	t.Helper()
	return storedFlowOpts(t, dataDir, flowID, body, storedOpts{contentType: contentType, status: status, query: query, browserID: browserID})
}

func strPtr(s string) *string { return &s }

func intPtr(i int) *int { return &i }

func storedFlowOpts(t testing.TB, dataDir, flowID string, body []byte, o storedOpts) flowstore.Record {
	t.Helper()
	flowDir := filepath.Join(dataDir, "flows", flowID)
	if err := os.MkdirAll(flowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := "/" + flowID + ".txt"
	if o.query != "" {
		path += "?" + o.query
	}
	if !o.noRequest {
		req := "GET " + path + " HTTP/1.1\r\nHost: fixture.local\r\nAccept: */*\r\n"
		for _, line := range o.requestHeaders {
			req += line + "\r\n"
		}
		if err := os.WriteFile(filepath.Join(flowDir, "request"), []byte(req+"\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rec := flowstore.Record{
		ID: flowID, Method: "GET", Scheme: "http", Host: "fixture.local", Port: 80, Path: path,
		StatusCode: &o.status, TotalDuration: new(float64),
	}
	*rec.TotalDuration = 1
	if o.browserID != "" {
		rec.BrowserID = strPtr(o.browserID)
	}
	if o.noResponse {
		return rec
	}
	bodyFile := "flows/" + flowID + "/response_body.txt"
	if err := os.WriteFile(filepath.Join(dataDir, bodyFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	header := fmt.Sprintf("HTTP/1.1 %d X\r\nContent-Type: %s\r\n", o.status, o.contentType)
	for _, line := range o.responseHeaders {
		header += line + "\r\n"
	}
	if err := os.WriteFile(filepath.Join(flowDir, "response_headers"), []byte(header+"\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	rec.BodyFile = strPtr(bodyFile)
	rec.BodySHA256 = strPtr(hex.EncodeToString(sum[:]))
	return rec
}

func fixtureSource(t testing.TB, family string) (string, string) {
	t.Helper()
	path := filepath.Join(fixtureRoot, "rules", family, "rule.js")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(src), path
}

func fixtureAssets(t testing.TB, ruleFile string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(ruleFile))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".js" {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	return out
}

func loadCorpus(t testing.TB) corpusDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "parity", "corpus.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc corpusDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func materialiseCorpus(t *testing.T, dataDir string, doc corpusDoc) []flowstore.Record {
	t.Helper()
	contentTypes := map[string]string{".html": "text/html", ".js": "text/javascript", ".txt": "text/plain", ".xml": "text/xml"}
	var records []flowstore.Record
	for _, spec := range doc.Flows {
		flowDir := filepath.Join(dataDir, "flows", spec.ID)
		if err := os.MkdirAll(flowDir, 0o755); err != nil {
			t.Fatal(err)
		}
		host, port := doc.Host, doc.Port
		if spec.Host != "" {
			host = spec.Host
		}
		if spec.Port != nil {
			port = *spec.Port
		}
		request := "GET " + spec.Path + " HTTP/1.1\r\nHost: " + host + "\r\nAccept: */*\r\n"
		for _, line := range spec.RequestHeaders {
			request += line + "\r\n"
		}
		if err := os.WriteFile(filepath.Join(flowDir, "request"), []byte(request+"\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := flowstore.Record{
			ID: spec.ID, Method: "GET", Scheme: "http", Host: host, Port: port, Path: spec.Path,
			StatusCode: intPtr(200), TotalDuration: new(float64),
		}
		*rec.TotalDuration = 12.5
		if spec.Scheme != "" {
			rec.Scheme = spec.Scheme
		}
		if spec.BrowserID != "" {
			rec.BrowserID = strPtr(spec.BrowserID)
		}
		if spec.Status != nil {
			rec.StatusCode = spec.Status
		}
		if spec.Error != "" {
			rec.Error = strPtr(spec.Error)
		}
		if spec.NoResponse {
			records = append(records, rec)
			continue
		}
		name := "response_body.txt"
		var body []byte
		if spec.Fixture != "" {
			name = spec.Fixture
			body = readFixture(t, spec.Fixture)
		} else if spec.BodyHex != "" {
			hexText := strings.ReplaceAll(spec.BodyHex, " ", "")
			body = make([]byte, hex.DecodedLen(len(hexText)))
			if _, err := hex.Decode(body, []byte(hexText)); err != nil {
				t.Fatal(err)
			}
		} else {
			body = []byte(spec.Body)
		}
		body = append(bytes.Repeat([]byte("x"), spec.Pad), body...)
		contentType := spec.ContentType
		if contentType == "" {
			contentType = contentTypes[filepath.Ext(name)]
		}
		bodyFile := "flows/" + spec.ID + "/" + name
		if err := os.WriteFile(filepath.Join(dataDir, bodyFile), body, 0o644); err != nil {
			t.Fatal(err)
		}
		header := fmt.Sprintf("HTTP/1.1 %d X\r\nContent-Type: %s\r\n", *rec.StatusCode, contentType)
		for _, line := range spec.Headers {
			header += line + "\r\n"
		}
		if err := os.WriteFile(filepath.Join(flowDir, "response_headers"), []byte(header+"\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		rec.BodyFile = strPtr(bodyFile)
		rec.BodySHA256 = strPtr(hex.EncodeToString(sum[:]))
		records = append(records, rec)
	}
	return records
}

func readFixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtureRoot, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func slotDir(t *testing.T, h *session, scope, name string) string {
	t.Helper()
	dir := h.dataDir
	if scope == "global" {
		dir = h.cfgHome
	}
	return filepath.Join(dir, "rules", name)
}

func listFiles(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func disabledDir(h *session) string { return filepath.Join(h.dataDir, "scanner", "disabled") }

const canaryRule = `const RULES = [
    {
        id: "user.ticket06-canary",
        severity: Severity.MEDIUM,
        title: "Ticket06 canary marker disclosed",
        body_patterns: [String.raw` + "`odda-ticket06-canary`" + `],
    },
];
`

const altRule = `const RULES = [
    {
        id: "user.ticket06-alt",
        severity: Severity.LOW,
        title: "Ticket06 alt marker disclosed",
        body_patterns: [String.raw` + "`odda-ticket06-canary`" + `],
    },
];
`

const canaryV2Rule = `const RULES = [
    {
        id: "user.ticket06-canary",
        severity: Severity.HIGH,
        title: "Ticket06 canary v2",
        body_patterns: [String.raw` + "`odda-ticket06-canary`" + `],
    },
];
`

const pairRule = `const RULES = [
    {
        id: "user.t33-a",
        severity: Severity.LOW,
        title: "Ticket33 pair member a",
        body_patterns: [String.raw` + "`odda-ticket06-canary`" + `],
    },
    {
        id: "user.t33-b",
        severity: Severity.LOW,
        title: "Ticket33 pair member b",
        body_patterns: [String.raw` + "`odda-ticket06-canary`" + `],
    },
];
`

const (
	sentinelSlot = "zz-sentinel"
	sentinelRule = `const RULES = [{id: "user.zz-sentinel", severity: Severity.INFO, title: "sentinel", body_patterns: [String.raw` + "`zz-sentinel-marker-5f3a`" + `]}];`
)

const t33Body = "<html><body>ticket33 page; Traceback (most recent call last): File \"/app/t33.py\"; canary odda-ticket06-canary present</body></html>\n"
