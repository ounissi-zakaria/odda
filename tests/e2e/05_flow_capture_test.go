package e2e

// See ADR-0045.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestCapturedFlowLandsInFlowstore(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	proxy := h.ProxyURL()
	if !strings.HasPrefix(proxy, "http://127.0.0.1:") {
		t.Fatalf("proxy_url %q", proxy)
	}

	r := e2efix.Curl(t, fx.Base()+"/?marker=flow-capture-test", proxy, "-o", "/dev/null", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("curl: %q %q", r.Stdout, r.Stderr)
	}

	flow := h.WaitFlow("flow-capture-test")
	flowID := asStr(flow["id"])
	ts := asStr(flow["ts"])
	if len(ts) != len(flowstore.TSLayout) {
		t.Fatalf("flow ts = %q, want fixed-width %s", ts, flowstore.TSLayout)
	}
	if _, err := time.Parse(flowstore.TSLayout, ts); err != nil {
		t.Fatalf("flow ts %q: %v", ts, err)
	}

	if _, err := os.Stat(filepath.Join(h.DataDir, "flows", "flows.jsonl")); err != nil {
		t.Fatalf("flows.jsonl: %v", err)
	}
	if h.FlowCount() < 1 {
		t.Fatal("no flows")
	}
	flowDir := filepath.Join(h.DataDir, "flows", flowID)
	for _, name := range []string{"request", "response_headers", "response_body.html"} {
		fi, err := os.Stat(filepath.Join(flowDir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if mode := fi.Mode().Perm(); mode != 0o444 {
			t.Fatalf("%s mode %o", name, mode)
		}
	}
}

func TestIdenticalResponseBodiesShareOneObject(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	proxy := h.ProxyURL()
	for _, marker := range []string{"dedupe-a", "dedupe-b"} {
		r := e2efix.Curl(t, fx.Base()+"/?marker="+marker, proxy, "-o", "/dev/null", "-w", "%{http_code}")
		if r.Stdout != "200" {
			t.Fatalf("curl %s: %q %q", marker, r.Stdout, r.Stderr)
		}
	}

	first := h.WaitFlow("dedupe-a")
	second := h.WaitFlow("dedupe-b")
	if first["body_sha256"] != second["body_sha256"] {
		t.Fatalf("distinct digests %v %v", first["body_sha256"], second["body_sha256"])
	}
	digest := asStr(first["body_sha256"])

	objectsDir := filepath.Join(h.DataDir, "objects")
	entries, err := os.ReadDir(objectsDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != digest {
		t.Fatalf("objects dir holds %v", names)
	}

	bodyOne := filepath.Join(h.DataDir, asStr(first["body_file"]))
	bodyTwo := filepath.Join(h.DataDir, asStr(second["body_file"]))
	if filepath.Dir(bodyOne) != filepath.Join(h.DataDir, "flows", asStr(first["id"])) || filepath.Dir(bodyTwo) != filepath.Join(h.DataDir, "flows", asStr(second["id"])) {
		t.Fatalf("bodies not linked into their flow dirs: %s %s", bodyOne, bodyTwo)
	}
	content, err := os.ReadFile(bodyOne)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("digest mismatch")
	}
	other, _ := os.ReadFile(bodyTwo)
	if string(other) != string(content) {
		t.Fatal("linked bodies differ")
	}
	for _, f := range []string{bodyOne, bodyTwo, filepath.Join(objectsDir, digest)} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o444 || fi.Size() != int64(len(content)) {
			t.Fatalf("%s mode %o size %d", f, fi.Mode().Perm(), fi.Size())
		}
		if links := linkCount(f); links != 3 {
			t.Fatalf("%s link count %d", f, links)
		}
	}
}

func TestProxiedGzipResponseStoredDecodedScannedAndHarvested(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	proxy := h.ProxyURL()

	h.Call("rule_install", map[string]any{
		"name": "gz-check",
		"source": `const RULES = [{
			id: "test.gzip-sink",
			severity: Severity.MEDIUM,
			title: "Gzip decoded body match",
			body_patterns: ["innerHTML\\s*=\\s*decoded_gz_sink"],
		}];`,
	})

	payload := `<a href="/offers/decoded-marker">offers</a><script>el.innerHTML = decoded_gz_sink;</script>`
	target := fmt.Sprintf("https://127.0.0.1:%d/gz?body=%s&status=200&header=Content-Type:text/html&gzip=1", dyn.Port, url.QueryEscape(payload))
	r := e2efix.Curl(t, target, proxy, "-k", "--compressed")
	if r.ExitCode != 0 || !strings.Contains(r.Stdout, "/offers/decoded-marker") {
		t.Fatalf("curl: code=%d stdout=%q stderr=%q", r.ExitCode, r.Stdout, r.Stderr)
	}

	flow := h.WaitFlow("/gz?")
	flowID := asStr(flow["id"])
	stored := string(flowFile(t, h, flowID, "response_body.html"))
	if stored != payload {
		t.Fatalf("stored body = %q, want %q", stored, payload)
	}
	if !strings.Contains(strings.ToLower(string(flowFile(t, h, flowID, "response_headers"))), "content-encoding: gzip") {
		t.Fatalf("response_headers missing content-encoding: %q", flowFile(t, h, flowID, "response_headers"))
	}

	linksPath := filepath.Join(h.DataDir, "fas", "links.jsonl")
	findingsPath := filepath.Join(h.DataDir, "scanner", "findings.jsonl")
	deadline := time.Now().Add(5 * time.Second)
	var gotLink, gotFinding bool
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(linksPath); err == nil && strings.Contains(string(data), "/offers/decoded-marker") {
			gotLink = true
		}
		if data, err := os.ReadFile(findingsPath); err == nil && strings.Contains(string(data), `"test.gzip-sink"`) {
			gotFinding = true
		}
		if gotLink && gotFinding {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	links, _ := os.ReadFile(linksPath)
	findings, _ := os.ReadFile(findingsPath)
	t.Fatalf("gotLink=%v gotFinding=%v\nlinks=%s\nfindings=%s", gotLink, gotFinding, links, findings)
}
