package e2e

// See ADR-0045.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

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
