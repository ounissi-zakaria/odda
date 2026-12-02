package e2e

// See ADR-0018, ADR-0024, ADR-0041.

import (
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

// startAt boots a session over an existing data dir, the way a restart does;
// the returned func shuts the session down (also registered as cleanup).
func startAt(t *testing.T, dataDir, cfgHome string) (*Harness, func()) {
	t.Helper()
	h := StartOn(t, dataDir, cfgHome)
	return h, h.Shutdown
}

func newConfigHome(t *testing.T) string {
	t.Helper()
	return e2efix.TempConfigHome(t)
}

// proxyOpener mirrors urllib's ProxyHandler for plain http targets.
func proxyOpener(t *testing.T, proxyURL string) *http.Client {
	t.Helper()
	u, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}, Timeout: 15 * time.Second}
}

// fetchHeaders returns the response headers lowercased, last duplicate winning.
func fetchHeaders(t *testing.T, c *http.Client, target string) map[string]string {
	t.Helper()
	resp, err := c.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	out := map[string]string{}
	for k, v := range resp.Header {
		out[strings.ToLower(k)] = v[len(v)-1]
	}
	return out
}

func scriptPath(h *Harness, name string) string {
	return filepath.Join(h.DataDir, "proxy-scripts", name, "script.js")
}

func flowText(t *testing.T, h *Harness, flowID, name string) string {
	t.Helper()
	return string(flowFile(t, h, flowID, name))
}

func linkCount(path string) uint64 {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0
	}
	return uint64(st.Nlink)
}
