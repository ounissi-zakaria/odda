package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/config"
	oddamcp "github.com/ounissi-zakaria/odda/internal/mcp"
	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0027.

type Harness struct {
	T        *testing.T
	Ctx      context.Context
	DataDir  string
	CfgHome  string
	session  *mcp.ClientSession
	state    *oddaState
	proxyURL string
	shutdown func()
}

type oddaState = oddamcp.State

var binPath string

func TestMain(m *testing.M) {
	root, _ := filepath.Abs("../..")
	sum := sha256.Sum256([]byte(root))
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("odda-e2e-bin-%d-%x", os.Getuid(), sum[:4]))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	binPath = filepath.Join(dir, "odda")
	build := exec.Command("go", "build", "-o", binPath, "./cmd/odda")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building odda: %v\n%s", err, out)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func Start(t *testing.T) *Harness { return StartWithConfig(t, "") }

func StartStrict(t *testing.T) *Harness {
	t.Helper()
	return StartOn(t, t.TempDir(), e2efix.TempConfigHome(t))
}

func StartWithConfig(t *testing.T, toml string) *Harness {
	t.Helper()
	dataDir := t.TempDir()
	if toml != "" {
		os.WriteFile(filepath.Join(dataDir, "config.toml"), []byte(toml), 0o644)
	}
	cfgHome := e2efix.TempConfigHome(t)
	os.WriteFile(filepath.Join(cfgHome, "config.toml"), []byte("insecure = true\n"), 0o644)
	return StartOn(t, dataDir, cfgHome)
}

func StartOn(t *testing.T, dataDir, cfgHome string) *Harness {
	t.Helper()
	cfg, err := config.Load(filepath.Join(cfgHome, "config.toml"), filepath.Join(dataDir, "config.toml"))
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
	_ = mcp.AddSendingCustomMethod[*mcp.ListResourcesParams, *listSkillsOut](client, "skills/list")
	_ = mcp.AddSendingCustomMethod[*getSkillParams, *getSkillOut](client, "skills/get")
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect: %v", err)
	}
	h.session = session
	var once sync.Once
	h.shutdown = func() {
		once.Do(func() {
			session.Close()
			cancel()
			<-done
			st.Close()
		})
	}
	t.Cleanup(h.Shutdown)
	return h
}

func (h *Harness) Shutdown() { h.shutdown() }

func (h *Harness) writeConfig(dir, toml string) {
	h.T.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.T.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(toml), 0o644); err != nil {
		h.T.Fatal(err)
	}
}

func (h *Harness) WriteProjectConfig(toml string) { h.T.Helper(); h.writeConfig(h.DataDir, toml) }

func (h *Harness) WriteGlobalConfig(toml string) { h.T.Helper(); h.writeConfig(h.CfgHome, toml) }

func (h *Harness) RemoveProjectConfig() {
	h.T.Helper()
	if err := os.Remove(filepath.Join(h.DataDir, "config.toml")); err != nil && !os.IsNotExist(err) {
		h.T.Fatal(err)
	}
}

func (h *Harness) ReloadConfig() map[string]any {
	h.T.Helper()
	return asMap(h.Call("config_reload", map[string]any{}))
}

func (h *Harness) CallRaw(tool string, args map[string]any) (*mcp.CallToolResult, error) {
	h.T.Helper()
	ctx, cancel := context.WithTimeout(h.Ctx, 120*time.Second)
	defer cancel()
	return h.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
}

func (h *Harness) CallErr(tool string, args map[string]any) string {
	h.T.Helper()
	r, err := h.CallRaw(tool, args)
	if err != nil {
		h.T.Fatalf("%s: transport error: %v", tool, err)
	}
	if !r.IsError {
		h.T.Fatalf("%s unexpectedly succeeded: %v", tool, r.StructuredContent)
	}
	text := ""
	if len(r.Content) > 0 {
		text = r.Content[0].(*mcp.TextContent).Text
	}
	return strings.TrimPrefix(text, "Error executing tool "+tool+": ")
}

func (h *Harness) Call(tool string, args map[string]any) any {
	h.T.Helper()
	r, err := h.CallRaw(tool, args)
	if err != nil {
		h.T.Fatalf("%s: transport error: %v", tool, err)
	}
	if r.IsError {
		h.T.Fatalf("%s errored: %s", tool, texts(r))
	}
	if r.StructuredContent != nil {
		sc := normalize(r.StructuredContent)
		if m, ok := sc.(map[string]any); ok && len(m) == 1 {
			if inner, has := m["result"]; has {
				return inner
			}
		}
		return sc
	}
	if len(r.Content) > 0 {
		return r.Content[0].(*mcp.TextContent).Text
	}
	return nil
}

func texts(r *mcp.CallToolResult) string {
	var out []string
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out = append(out, tc.Text)
		}
	}
	return strings.Join(out, "\n")
}

func normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func (h *Harness) ProxyURL() string {
	h.T.Helper()
	if h.proxyURL == "" {
		h.proxyURL = h.Call("proxy_url", map[string]any{}).(string)
	}
	return h.proxyURL
}

func (h *Harness) ReadResource(uri string) string {
	h.T.Helper()
	res, err := h.session.ReadResource(h.Ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		h.T.Fatalf("read resource %s: %v", uri, err)
	}
	if len(res.Contents) == 0 {
		h.T.Fatalf("resource %s has no contents", uri)
	}
	return res.Contents[0].Text
}

func (h *Harness) OpenBrowser(url ...string) (string, int) {
	h.T.Helper()
	r := asMap(h.Call("browser_open", map[string]any{}))
	bid, _ := r["browser_id"].(string)
	if !regexp.MustCompile(`^[a-z]{5}$`).MatchString(bid) {
		h.T.Fatalf("browser_id not a token: %q", bid)
	}
	tid := int(asFloat(r["tab_id"]))
	if len(url) > 0 {
		h.Navigate(bid, tid, url[0])
	}
	return bid, tid
}

func (h *Harness) Eval(bid string, tid int, js string) string {
	h.T.Helper()
	r, err := h.CallRaw("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": js})
	if err != nil {
		h.T.Fatalf("eval: %v", err)
	}
	if r.IsError {
		h.T.Fatalf("eval errored: %s", texts(r))
	}
	return r.Content[0].(*mcp.TextContent).Text
}

func (h *Harness) WaitFor(bid string, tid int, expr string, timeout ...float64) string {
	h.T.Helper()
	t := 10.0
	if len(timeout) > 0 {
		t = timeout[0]
	}
	r, err := h.CallRaw("wait_for", map[string]any{"browser_id": bid, "tab_id": tid, "expression": expr, "timeout": t})
	if err != nil {
		h.T.Fatalf("wait_for: %v", err)
	}
	if r.IsError {
		h.T.Fatalf("wait_for errored: %s", texts(r))
	}
	return r.Content[0].(*mcp.TextContent).Text
}

func (h *Harness) Navigate(bid string, tid int, url string, kwargs ...map[string]any) map[string]any {
	h.T.Helper()
	args := map[string]any{"browser_id": bid, "tab_id": tid, "url": url}
	for _, kw := range kwargs {
		for k, v := range kw {
			args[k] = v
		}
	}
	return asMap(h.Call("navigate", args))
}

func (h *Harness) PageSnapshot(bid string, tid int) string {
	return h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid}).(string)
}

func (h *Harness) WriteRequest(name string, raw []byte) string {
	h.T.Helper()
	d := filepath.Join(h.DataDir, "requests", name)
	os.MkdirAll(d, 0o755)
	p := filepath.Join(d, "request")
	os.WriteFile(p, raw, 0o644)
	return p
}

func (h *Harness) flowLines() []string {
	data, err := os.ReadFile(filepath.Join(h.DataDir, "flows", "flows.jsonl"))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (h *Harness) FlowCount() int { return len(h.flowLines()) }

func (h *Harness) FlowRecord(id string) map[string]any {
	h.T.Helper()
	for _, r := range h.Records() {
		if r["id"] == id {
			return r
		}
	}
	h.T.Fatalf("flow %s not in flows.jsonl", id)
	return nil
}

func (h *Harness) Records() []map[string]any {
	var out []map[string]any
	for _, l := range h.flowLines() {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func (h *Harness) FlowsWith(marker string) []map[string]any {
	var out []map[string]any
	for _, l := range h.flowLines() {
		if strings.Contains(l, marker) {
			var m map[string]any
			if json.Unmarshal([]byte(l), &m) == nil {
				out = append(out, m)
			}
		}
	}
	return out
}

func (h *Harness) WaitFlow(marker string) map[string]any {
	h.T.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if flows := h.FlowsWith(marker); len(flows) > 0 {
			return flows[0]
		}
		if time.Now().After(deadline) {
			h.T.Fatalf("no flow matching %q flushed to disk", marker)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *Harness) FindingsFor(flowID string) []map[string]any {
	data, err := os.ReadFile(filepath.Join(h.DataDir, "scanner", "findings.jsonl"))
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, l := range strings.Split(string(data), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["flow_id"] == flowID {
			out = append(out, m)
		}
	}
	return out
}

func (h *Harness) WaitFinding(flowID string) map[string]any {
	h.T.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if f := h.FindingsFor(flowID); len(f) > 0 {
			return f[0]
		}
		if time.Now().After(deadline) {
			h.T.Fatalf("no finding for flow %q in findings.jsonl", flowID)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *Harness) SeedSlot(family string) any {
	h.T.Helper()
	file, err := filepath.Abs(filepath.Join("..", "e2e", "fixtures", "rules", family, "rule.js"))
	if err != nil {
		h.T.Fatal(err)
	}
	return h.Call("rule_install", map[string]any{"name": family, "file": file, "assets": slotAssets(file), "force": true})
}

func slotAssets(ruleFile string) []string {
	entries, err := os.ReadDir(filepath.Dir(ruleFile))
	if err != nil {
		return nil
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

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func asInt(v any) int { return int(asFloat(v)) }

func asStr(v any) string {
	s, _ := v.(string)
	return s
}
