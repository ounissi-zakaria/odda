// See ADR-0018.
package proxyscript

import (
	"log"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/paths"
)

const (
	DirName        = "proxy-scripts"
	ScriptFilename = "script.js"
	hookTimeout    = 5 * time.Second
)

var hookNames = []string{"request", "response", "websocket_message"}

type Manager struct {
	mu      sync.Mutex
	scripts map[string]*script
	logger  *log.Logger
}

func NewManager() *Manager {
	return &Manager{scripts: map[string]*script{}, logger: log.New(os.Stderr, "odda proxy-script: ", log.LstdFlags)}
}

func (m *Manager) SetLogger(l *log.Logger) {
	if l == nil {
		return
	}
	m.mu.Lock()
	m.logger = l
	m.mu.Unlock()
}

func (m *Manager) logf(format string, args ...any) {
	m.mu.Lock()
	logger := m.logger
	m.mu.Unlock()
	logger.Printf(format, args...)
}

func ScriptsDir(dataDir string) string { return filepath.Join(dataDir, DirName) }

func ScriptPath(dataDir, name string) string {
	return filepath.Join(ScriptsDir(dataDir), name, ScriptFilename)
}

func (m *Manager) NameExists(dataDir, name string) bool {
	_, err := os.Stat(ScriptPath(dataDir, name))
	return err == nil
}

func checkName(name string) error {
	if !paths.IsSingleSegment(name) {
		return errs.Param("Invalid proxy-script name %q: a script name is a single directory name — no '/' or '\\', and not empty, '.', or '..'", name)
	}
	return nil
}

func (m *Manager) Install(dataDir, name, source string, force bool) (map[string]any, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if strings.TrimSpace(source) == "" {
		return nil, errs.Param("source is empty")
	}
	if !force && m.NameExists(dataDir, name) {
		return nil, errs.Param("Proxy-script '%s' already installed. Use force to overwrite.", name)
	}
	m.dropLive(name)
	path := ScriptPath(dataDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, errs.Param("Failed to write proxy-script '%s': %v", name, err)
	}
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		return nil, errs.Param("Failed to write proxy-script '%s': %v", name, err)
	}
	s, err := m.load(name, source)
	if err != nil {
		m.logf("Failed to exec proxy-script '%s': %v", name, err)
		return nil, errs.Param("Failed to exec proxy-script '%s' (see server log)", name)
	}
	m.mu.Lock()
	m.scripts[name] = s
	m.mu.Unlock()
	return map[string]any{"name": name, "size": len(source)}, nil
}

func (m *Manager) dropLive(name string) {
	m.mu.Lock()
	s := m.scripts[name]
	delete(m.scripts, name)
	m.mu.Unlock()
	if s != nil {
		s.close()
	}
}

func (m *Manager) List(dataDir string) []map[string]any {
	entries, err := os.ReadDir(ScriptsDir(dataDir))
	if err != nil {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := os.Stat(ScriptPath(dataDir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, map[string]any{"name": e.Name(), "size": info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	return out
}

func (m *Manager) Remove(dataDir, name string) (map[string]any, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	m.dropLive(name)
	dir := filepath.Join(ScriptsDir(dataDir), name)
	if _, err := os.Stat(dir); err != nil {
		return nil, errs.Param("Proxy-script '%s' not found", name)
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, errs.Param("Failed to remove proxy-script '%s': %v", name, err)
	}
	return map[string]any{"name": name, "removed": true}, nil
}

func (m *Manager) RestoreOnBoot(dataDir string) {
	entries, err := os.ReadDir(ScriptsDir(dataDir))
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		source, err := os.ReadFile(ScriptPath(dataDir, name))
		if err != nil {
			continue
		}
		s, err := m.load(name, string(source))
		if err != nil {
			m.logf("%v", err)
			m.logf("Skipping proxy-script '%s' on boot (exec failed; see preceding error)", name)
			continue
		}
		m.mu.Lock()
		m.scripts[name] = s
		m.mu.Unlock()
		m.logf("Restored proxy-script '%s'", name)
	}
}

func (m *Manager) live() []*script {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*script, 0, len(m.scripts))
	for _, s := range m.scripts {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (m *Manager) Request(ex *exchange.Exchange) error {
	for _, s := range m.live() {
		s.call("request", ex, nil, m)
	}
	return nil
}

func (m *Manager) Response(ex *exchange.Exchange) error {
	for _, s := range m.live() {
		s.call("response", ex, nil, m)
	}
	return nil
}

func (m *Manager) WSMessage(ex *exchange.Exchange, msg exchange.WSMessage) error {
	for _, s := range m.live() {
		s.call("websocket_message", ex, &msg, m)
	}
	return nil
}

type script struct {
	name  string
	vm    *goja.Runtime
	mu    sync.Mutex
	hooks map[string]goja.Callable
}

func (m *Manager) load(name, source string) (*script, error) {
	vm := goja.New()
	s := &script{name: name, vm: vm, hooks: map[string]goja.Callable{}}
	s.installHostAPI(m)
	timer := time.AfterFunc(hookTimeout, func() {
		vm.Interrupt("proxy-script '" + name + "' exceeded " + hookTimeout.String() + " while loading")
	})
	_, err := vm.RunString(source)
	timer.Stop()
	if err != nil {
		return nil, err
	}
	for _, h := range hookNames {
		if fn, ok := goja.AssertFunction(vm.Get(h)); ok {
			s.hooks[h] = fn
		}
	}
	return s, nil
}

func (s *script) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vm.Interrupt("proxy-script '" + s.name + "' removed")
	s.hooks = map[string]goja.Callable{}
}

func (s *script) call(hook string, ex *exchange.Exchange, msg *exchange.WSMessage, m *Manager) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn := s.hooks[hook]
	if fn == nil {
		return
	}
	snap := takeSnapshot(ex, msg)
	flow := s.buildFlow(ex)
	args := []goja.Value{flow}
	if msg != nil {
		args = append(args, s.buildWSMessage(msg))
	}
	timer := time.AfterFunc(hookTimeout, func() {
		s.vm.Interrupt("proxy-script '" + s.name + "' " + hook + " hook exceeded " + hookTimeout.String())
	})
	_, err := fn(goja.Undefined(), args...)
	timer.Stop()
	if err != nil {
		snap.restore(ex, msg)
		m.logf("proxy-script '%s' %s hook failed: %v", s.name, hook, err)
	}
}

type snapshot struct {
	metadata   map[string]any
	reqHeaders httpx.Headers
	reqBody    []byte
	reqMethod  string
	reqTarget  string
	resp       *httpx.Response
	err        error
	msg        exchange.WSMessage
}

func takeSnapshot(ex *exchange.Exchange, msg *exchange.WSMessage) snapshot {
	snap := snapshot{metadata: maps.Clone(ex.Metadata), reqHeaders: ex.Request.Headers.Clone(), reqBody: ex.Request.Body, reqMethod: ex.Request.Method, reqTarget: ex.Request.Target, err: ex.Err}
	if ex.Response != nil {
		copied := *ex.Response
		copied.Headers = ex.Response.Headers.Clone()
		snap.resp = &copied
	}
	if msg != nil {
		snap.msg = *msg
	}
	return snap
}

func (s snapshot) restore(ex *exchange.Exchange, msg *exchange.WSMessage) {
	if ex.Metadata != nil && s.metadata != nil {
		clear(ex.Metadata)
		maps.Copy(ex.Metadata, s.metadata)
	}
	ex.Request.Headers = s.reqHeaders
	ex.Request.Body = s.reqBody
	ex.Request.Method = s.reqMethod
	ex.Request.Target = s.reqTarget
	ex.Response = s.resp
	ex.Err = s.err
	if msg != nil {
		*msg = s.msg
	}
}
