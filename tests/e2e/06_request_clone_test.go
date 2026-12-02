package e2e

// See ADR-0019.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestRequestCloneWritesRequestAndMeta(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	url := dyn.TLSBase() + "/a?body=clone-test&status=200&header=Content-Type:application/json"
	r := e2efix.Curl(t, url, h.ProxyURL(), "-o", "/dev/null", "-w", "curl_status=%{http_code}")
	if !strings.Contains(r.Stdout, "curl_status=200") {
		t.Fatalf("curl: %q %q", r.Stdout, r.Stderr)
	}
	rec := h.WaitFlow("clone-test")
	flowID := asStr(rec["id"])

	sc := asMap(h.Call("request_clone", map[string]any{"flow_id": flowID, "name": "clone-test"}))
	if sc["flow_id"] != flowID || sc["scheme"] != "https" || sc["host"] != "127.0.0.1" {
		t.Fatalf("request_clone %v", sc)
	}
	d := filepath.Join(h.DataDir, "requests", "clone-test")
	for _, name := range []string{"request", "meta.json"} {
		fi, err := os.Stat(filepath.Join(d, name))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestRequestCloneCollisionThenForceOverwrites(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	url := dyn.TLSBase() + "/a?body=clone-force&status=200&header=Content-Type:application/json"
	r := e2efix.Curl(t, url, h.ProxyURL(), "-o", "/dev/null", "-w", "curl_status=%{http_code}")
	if !strings.Contains(r.Stdout, "curl_status=200") {
		t.Fatalf("curl: %q %q", r.Stdout, r.Stderr)
	}
	rec := h.WaitFlow("clone-force")
	flowID := asStr(rec["id"])

	h.Call("request_clone", map[string]any{"flow_id": flowID, "name": "clone-force"})
	err := h.CallErr("request_clone", map[string]any{"flow_id": flowID, "name": "clone-force"})
	if !strings.Contains(err, "already exists") {
		t.Fatalf("collision error %q", err)
	}
	sc := asMap(h.Call("request_clone", map[string]any{"flow_id": flowID, "name": "clone-force", "force": true}))
	if sc["name"] != "clone-force" {
		t.Fatalf("forced clone %v", sc)
	}
}
