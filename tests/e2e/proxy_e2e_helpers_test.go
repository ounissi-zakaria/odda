package e2e

// See ADR-0018, ADR-0024, ADR-0041.

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/config"
	oddamcp "github.com/ounissi-zakaria/odda/internal/mcp"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

// startAt boots a session over an existing data dir, the way a restart does;
// the returned func shuts the session down (also registered as cleanup).
func startAt(t *testing.T, dataDir, cfgHome string) (*Harness, func()) {
	t.Helper()
	cfg, err := config.Load(nil, filepath.Join(cfgHome, "config.toml"), filepath.Join(dataDir, ".odda", "config.toml"))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	st, err := oddamcp.NewState(cfg, dataDir, cfgHome)
	if err != nil {
		t.Fatalf("session boot: %v", err)
	}
	h := &Harness{T: t, Ctx: context.Background(), DataDir: dataDir, CfgHome: cfgHome, state: st}
	server := oddamcp.NewServer(st)
	ct, stt := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Run(ctx, stt)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "odda-e2e", Version: "0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect: %v", err)
	}
	h.session = session
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			session.Close()
			cancel()
			<-done
			st.Close()
		})
	}
	t.Cleanup(shutdown)
	return h, shutdown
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
