// See ADR-0063.
package browser

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/chromeargs"
	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/display"
	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyregex"
)

type ProxyLister interface {
	Listen(browserID string) (string, error)
	Unlisten(url string) error
	CASPKIHash() string
}

type Manager struct {
	cfgHome      string
	cfg          config.Config
	staleTimeout time.Duration
	reaperWake   chan struct{}
	drv          Driver
	proxy        ProxyLister
	dataDir      string
	newDisplay   func() (displayHandle, error)
	ctx          context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	instances    map[string]*instance
	order        []string
	opening      map[string]bool
}

func newManager(cfgHome string, cfg config.Config, drv Driver, proxy ProxyLister, dataDir string) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	if abs, err := filepath.Abs(cfgHome); err == nil {
		cfgHome = abs
	}
	m := &Manager{
		cfgHome: cfgHome, cfg: cfg, staleTimeout: time.Duration(cfg.StaleBrowserTimeout) * time.Second,
		reaperWake: make(chan struct{}, 1),
		drv:        drv, proxy: proxy, dataDir: dataDir,
		ctx: ctx, cancel: cancel, instances: map[string]*instance{}, opening: map[string]bool{},
	}
	m.newDisplay = func() (displayHandle, error) {
		return display.New(m.vncBind(), display.ScreenWidth, display.ScreenHeight)
	}
	return m
}

func (m *Manager) vncBind() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.VNCBind
}

func (m *Manager) getStaleTimeout() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.staleTimeout
}

func (m *Manager) wakeReaper() {
	select {
	case m.reaperWake <- struct{}{}:
	default:
	}
}

func (m *Manager) setStaleTimeout(d time.Duration) {
	m.mu.Lock()
	m.staleTimeout = d
	m.mu.Unlock()
	m.wakeReaper()
}

func (m *Manager) UpdateConfig(cfg config.Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.staleTimeout = time.Duration(cfg.StaleBrowserTimeout) * time.Second
	m.mu.Unlock()
	m.wakeReaper()
}

func (m *Manager) OpenCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.instances) + len(m.opening)
}

// See ADR-0030.
func (m *Manager) mintToken() string {
	root := dynamic.BrowsersRoot(m.dataDir)
	token, _ := newBrowserToken(func(t string) bool {
		if _, live := m.instances[t]; live {
			return true
		}
		if m.opening[t] {
			return true
		}
		_, err := os.Stat(root + string(os.PathSeparator) + t)
		return err == nil
	})
	return token
}

func (m *Manager) liveInstances() ([]string, []*instance) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := append([]string{}, m.order...)
	insts := make([]*instance, 0, len(ids))
	for _, id := range ids {
		if inst, ok := m.instances[id]; ok {
			insts = append(insts, inst)
		}
	}
	return ids, insts
}

// See ADR-0032.
func (m *Manager) ListBrowsers() []map[string]any {
	rows := []map[string]any{}
	seen := map[string]bool{}
	_, insts := m.liveInstances()
	for _, inst := range insts {
		bid := inst.browserID
		seen[bid] = true
		inst.mu.Lock()
		tabCount := len(inst.tabs)
		disp := inst.display
		inst.mu.Unlock()
		rows = append(rows, map[string]any{
			"browser_id": bid, "state": "open", "tab_count": tabCount,
			"vnc_url": disp.VNCURL(), "novnc_url": disp.NoVNCURL(),
		})
	}
	if entries, err := os.ReadDir(dynamic.BrowsersRoot(m.dataDir)); err == nil {
		for _, entry := range entries {
			token := entry.Name()
			if seen[token] || !browserTokenRe.MatchString(token) {
				continue
			}
			profileDir := dynamic.RecordProfileDir(m.dataDir, token)
			if info, err := os.Stat(profileDir); err != nil || !info.IsDir() {
				continue
			}
			state := "closed"
			if openElsewhere(profileDir) {
				state = "open in another session"
			}
			rows = append(rows, map[string]any{"browser_id": token, "state": state})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["browser_id"].(string) < rows[j]["browser_id"].(string) })
	return rows
}

// See ADR-0063.
func (m *Manager) CloseAll() {
	m.cancel()
	_, insts := m.liveInstances()
	m.mu.Lock()
	m.instances = map[string]*instance{}
	m.order = nil
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, inst := range insts {
		wg.Add(1)
		go func(inst *instance) {
			defer wg.Done()
			inst.mu.Lock()
			inst.closing = true
			inst.mu.Unlock()
			_ = inst.close()
			m.unlisten(inst.proxyURL)
		}(inst)
	}
	wg.Wait()
}

func (m *Manager) unlisten(proxyURL string) {
	if proxyURL != "" && m.proxy != nil {
		_ = m.proxy.Unlisten(proxyURL)
	}
}

// See ADR-0063.
func (m *Manager) RunStaleReaper(ctx context.Context) {
	for {
		timeout := m.getStaleTimeout()
		if timeout <= 0 {
			select {
			case <-m.reaperWake:
				continue
			case <-ctx.Done():
				return
			case <-m.ctx.Done():
				return
			}
		}
		now := time.Now()
		ids, insts := m.liveInstances()
		for i, id := range ids {
			inst := insts[i]
			inst.mu.Lock()
			stale := !inst.closing && inst.inFlight == 0 && !now.Before(inst.lastUsed.Add(timeout))
			inst.mu.Unlock()
			if !stale {
				continue
			}
			if _, err := m.CloseBrowser(id); err != nil {
				log.Printf("stale close of browser %s failed; retrying next sweep: %v", id, err)
			}
		}
		_, insts = m.liveInstances()
		delay := timeout
		for _, inst := range insts {
			inst.mu.Lock()
			eligible := !inst.closing && inst.inFlight == 0
			deadline := inst.lastUsed.Add(timeout)
			inst.mu.Unlock()
			if !eligible {
				continue
			}
			if d := time.Until(deadline); d < delay {
				delay = d
			}
		}
		if delay < 0 {
			delay = 0
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-m.reaperWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-ctx.Done():
			timer.Stop()
			return
		case <-m.ctx.Done():
			timer.Stop()
			return
		}
	}
}

// See ADR-0030.
func (m *Manager) requireInstance(browserID string) (*instance, error) {
	bid := strings.ToLower(browserID)
	m.mu.Lock()
	inst := m.instances[bid]
	m.mu.Unlock()
	if inst == nil {
		if info, err := os.Stat(dynamic.RecordProfileDir(m.dataDir, bid)); err == nil && info.IsDir() {
			return nil, errs.Browser("Browser %s is not open.", browserID)
		}
		return nil, errs.Browser("Browser %s not found.", browserID)
	}
	inst.mu.Lock()
	closing := inst.closing
	inst.mu.Unlock()
	if closing {
		return nil, errs.Browser("Browser %s is closing.", browserID)
	}
	return inst, nil
}

// See ADR-0063.
func withInstance[T any](m *Manager, browserID string, fn func(*instance) (T, error)) (T, error) {
	inst, err := m.requireInstance(browserID)
	if err != nil {
		var zero T
		return zero, err
	}
	inst.enter()
	defer inst.leave()
	return fn(inst)
}

func chromeEnv(displayEnv map[string]string) map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "WAYLAND_DISPLAY" {
			env[k] = v
		}
	}
	for k, v := range displayEnv {
		env[k] = v
	}
	env["XDG_SESSION_TYPE"] = "x11"
	return env
}

// See ADR-0050, ADR-0032, ADR-0040.
func (m *Manager) createInstance(browserID string) (*instance, error) {
	proxyURL := ""
	var caSPKI string
	if m.proxy != nil {
		caSPKI = m.proxy.CASPKIHash()
		if caSPKI == "" {
			return nil, errors.New("proxy CA SPKI hash is empty")
		}
		var err error
		if proxyURL, err = m.proxy.Listen(browserID); err != nil {
			return nil, err
		}
	}
	cleanup := func(d displayHandle) {
		if d != nil {
			_ = d.Close()
		}
		m.unlisten(proxyURL)
	}
	chrome, err := FindChromeExecutable()
	if err != nil {
		cleanup(nil)
		return nil, err
	}
	type started struct {
		d   displayHandle
		err error
	}
	displayCh := make(chan started, 1)
	go func() {
		d, err := m.newDisplay()
		displayCh <- started{d, err}
	}()
	profile, err := prepareRecordProfile(m.dataDir, m.cfgHome, browserID)
	if err != nil {
		cleanup((<-displayCh).d)
		return nil, err
	}
	sd := <-displayCh
	if sd.err != nil {
		cleanup(nil)
		return nil, sd.err
	}
	disp := sd.d
	ctx, err := m.drv.LaunchPersistentContext(m.ctx, LaunchOptions{
		UserDataDir: profile, ExecutablePath: chrome, ProxyServer: proxyURL,
		Args: chromeargs.Build(profile, proxyURL, caSPKI), Env: chromeEnv(disp.Env()),
	})
	if err != nil {
		cleanup(disp)
		return nil, err
	}
	inst := newInstance(browserID, ctx, disp, proxyURL, m.dataDir)
	pages, err := ctx.Pages()
	if err == nil && len(pages) == 0 {
		var page Page
		page, err = ctx.NewPage()
		pages = []Page{page}
	}
	if err == nil {
		inst.claimPage(pages[0])
		_, err = inst.loadUserscriptExtension()
	}
	if err != nil {
		_ = inst.close()
		m.unlisten(proxyURL)
		return nil, err
	}
	return inst, nil
}

// See ADR-0032.
func (m *Manager) reopenInstance(browserID string) (*instance, error) {
	profileDir := dynamic.RecordProfileDir(m.dataDir, browserID)
	if info, err := os.Stat(profileDir); err != nil || !info.IsDir() {
		return nil, errs.Browser("Browser %s not found. Omit browser_id to open a fresh browser.", browserID)
	}
	if openElsewhere(profileDir) {
		return nil, errs.Browser("Browser %s is open in another session.", browserID)
	}
	return m.createInstance(browserID)
}

// See ADR-0030, ADR-0032, ADR-0040.
func (m *Manager) OpenBrowser(browserID *string) (map[string]any, error) {
	m.mu.Lock()
	bid := ""
	if browserID != nil {
		bid = strings.ToLower(*browserID)
	} else {
		bid = m.mintToken()
	}
	if _, open := m.instances[bid]; open {
		m.mu.Unlock()
		return nil, errs.Browser("Browser %s is already open.", bid)
	}
	if m.opening[bid] {
		m.mu.Unlock()
		return nil, errs.Browser("Browser %s is already opening.", bid)
	}
	if limit := m.cfg.MaxBrowsers; limit > 0 && len(m.instances)+len(m.opening) >= limit {
		m.mu.Unlock()
		return nil, errs.Browser("Browser limit reached (%d open). Close a browser before opening another.", limit)
	}
	m.opening[bid] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.opening, bid)
		m.mu.Unlock()
	}()
	var inst *instance
	var err error
	if browserID == nil {
		inst, err = m.createInstance(bid)
	} else {
		inst, err = m.reopenInstance(bid)
	}
	if err != nil {
		var be *errs.BrowserOperationError
		if errors.As(err, &be) {
			return nil, err
		}
		return nil, errs.Browser("Failed to open browser: %s", err)
	}
	m.mu.Lock()
	m.instances[bid] = inst
	m.order = append(m.order, bid)
	m.mu.Unlock()
	inst.mu.Lock()
	tabIDs := make([]int, 0, len(inst.tabs))
	for tabID := range inst.tabs {
		tabIDs = append(tabIDs, tabID)
	}
	disp := inst.display
	inst.mu.Unlock()
	sort.Ints(tabIDs)
	return map[string]any{
		"browser_id": inst.browserID, "tab_id": tabIDs[0], "status": "launched",
		"display": disp.Display(), "vnc_url": disp.VNCURL(), "novnc_url": disp.NoVNCURL(),
	}, nil
}

func (m *Manager) CloseBrowser(browserID string) (map[string]any, error) {
	inst, err := m.requireInstance(browserID)
	if err != nil {
		return nil, err
	}
	inst.mu.Lock()
	inst.closing = true
	inst.mu.Unlock()
	_ = inst.close()
	m.mu.Lock()
	if _, ok := m.instances[inst.browserID]; ok {
		delete(m.instances, inst.browserID)
		for i, id := range m.order {
			if id == inst.browserID {
				m.order = append(m.order[:i:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()
	m.unlisten(inst.proxyURL)
	return map[string]any{"browser_id": inst.browserID, "status": "closed"}, nil
}

func (m *Manager) ListTabs(browserID *string) ([]map[string]any, error) {
	if browserID != nil {
		return withInstance(m, *browserID, func(inst *instance) ([]map[string]any, error) {
			return []map[string]any{{"browser_id": inst.browserID, "tabs": inst.listTabs()}}, nil
		})
	}
	_, insts := m.liveInstances()
	result := []map[string]any{}
	for _, inst := range insts {
		result = append(result, map[string]any{"browser_id": inst.browserID, "tabs": inst.listTabs()})
	}
	return result, nil
}

// See ADR-0022.
func (m *Manager) OpenTab(browserID string, url *string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		target := ""
		if url != nil {
			target = *url
		}
		result, err := inst.openTab(target)
		if err != nil {
			return nil, err
		}
		if dialog, ok := result.(map[string]any); ok {
			return map[string]any{"browser_id": inst.browserID, "dialog": dialog["dialog"]}, nil
		}
		return map[string]any{"browser_id": inst.browserID, "tab_id": result, "status": "opened"}, nil
	})
}

// See ADR-0022, ADR-0040.
func (m *Manager) CloseTab(browserID string, tabID int) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		var closedDialog map[string]any
		for _, d := range inst.openDialogs() {
			if d["tab_id"] == tabID {
				closedDialog = map[string]any{"type": d["type"], "message": d["message"]}
			}
		}
		inst.mu.Lock()
		lastTab := len(inst.tabs) == 1
		inst.mu.Unlock()
		if err := inst.closeTab(tabID); err != nil {
			return nil, err
		}
		result := map[string]any{"browser_id": browserID, "tab_id": tabID, "status": "closed"}
		if closedDialog != nil {
			result["closed_dialog"] = closedDialog
		}
		if lastTab {
			if _, err := m.CloseBrowser(inst.browserID); err != nil {
				return nil, err
			}
			result["browser_closed"] = true
		}
		return result, nil
	})
}

// See ADR-0022.
func (m *Manager) HandleDialog(browserID string, tabID int, action string, promptText *string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.handleDialog(tabID, action, promptText)
	})
}

// See ADR-0022.
func (m *Manager) Navigate(browserID string, tabID int, url string, timeout time.Duration, waitUntil string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.navigate(tabID, url, timeout, waitUntil)
	})
}

func (m *Manager) Eval(browserID string, tabID int, js string, timeout time.Duration) (any, error) {
	return withInstance(m, browserID, func(inst *instance) (any, error) {
		v, err := inst.evalJS(tabID, js, timeout)
		return normalize(v), err
	})
}

// See ADR-0014.
func (m *Manager) WaitFor(browserID string, tabID int, expression string, timeout time.Duration) (any, error) {
	return withInstance(m, browserID, func(inst *instance) (any, error) {
		return inst.waitFor(tabID, expression, timeout)
	})
}

// See ADR-0028.
func (m *Manager) Screenshot(browserID string, tabID int, output *string, annotate bool) (string, string, error) {
	type capture struct{ path, legend string }
	shot, err := withInstance(m, browserID, func(inst *instance) (capture, error) {
		target := ""
		if output != nil {
			target = *output
		}
		path, legend, err := inst.screenshot(tabID, target, annotate)
		return capture{path, legend}, err
	})
	return shot.path, shot.legend, err
}

// See ADR-0026.
func (m *Manager) PageSnapshot(browserID string, tabID int, depth *int, boxes, diff bool) (string, error) {
	return withInstance(m, browserID, func(inst *instance) (string, error) {
		return inst.pageSnapshot(tabID, depth, boxes, diff)
	})
}

// See ADR-0026, ADR-0052.
func (m *Manager) PageFind(browserID string, tabID int, regex string, boxes bool) (string, error) {
	pattern, err := pyregex.Compile(regex, false)
	if err != nil {
		return "", errs.Param("Invalid regex: %s", err)
	}
	return withInstance(m, browserID, func(inst *instance) (string, error) {
		return inst.pageFind(tabID, pattern, boxes)
	})
}

func (m *Manager) PageClick(browserID string, tabID int, ref string, timeout time.Duration) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.pageClick(tabID, ref, timeout)
	})
}

func (m *Manager) PageClickCoords(browserID string, tabID int, x, y float64) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.pageClickCoords(tabID, x, y)
	})
}

func (m *Manager) PageHoverCoords(browserID string, tabID int, x, y float64) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.pageHoverCoords(tabID, x, y)
	})
}

func (m *Manager) PageFill(browserID string, tabID int, ref, value string, timeout time.Duration) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.pageFill(tabID, ref, value, timeout)
	})
}

func (m *Manager) PageHover(browserID string, tabID int, ref string, timeout time.Duration) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.pageHover(tabID, ref, timeout)
	})
}

func (m *Manager) PageUpload(browserID string, tabID int, ref string, files []string, timeout time.Duration) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.pageUpload(tabID, ref, files, timeout)
	})
}

func (m *Manager) EventListeners(browserID string, tabID int) ([]map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) ([]map[string]any, error) {
		return inst.listEventListeners(tabID)
	})
}

func (m *Manager) CookiesList(browserID, url string) ([]map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) ([]map[string]any, error) {
		return inst.cookiesList(url)
	})
}

func (m *Manager) CookiesClear(browserID string, name, domain, path *string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.cookiesClear(name, domain, path)
	})
}

func (m *Manager) CookiesSet(browserID string, cookies []map[string]any) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.cookiesSet(cookies)
	})
}

// See ADR-0005.
func (m *Manager) CoverageStart(browserID string, tabID int) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.coverageStart(tabID)
	})
}

// See ADR-0005.
func (m *Manager) CoverageSnapshot(browserID string, tabID int, opts dynamic.CoverageOptions) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.coverageSnapshot(tabID, opts)
	})
}

// See ADR-0005.
func (m *Manager) CoverageStop(browserID string, tabID int, opts dynamic.CoverageOptions) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.coverageStop(tabID, opts)
	})
}

// See ADR-0010.
func (m *Manager) UserscriptInstall(browserID, name, source string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		result, err := dynamic.Install(m.dataDir, inst.browserID, name, source)
		if err != nil {
			return nil, err
		}
		return m.withReload(inst, result, err)
	})
}

// See ADR-0010.
func (m *Manager) UserscriptRemove(browserID, name string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		result, err := dynamic.Remove(m.dataDir, inst.browserID, name)
		if err != nil {
			return nil, &errs.BrowserOperationError{Msg: err.Error()}
		}
		return m.withReload(inst, result, err)
	})
}

func (m *Manager) UserscriptList(browserID string) []map[string]any {
	return dynamic.ListScripts(m.dataDir, strings.ToLower(browserID))
}

// See ADR-0022.
func (m *Manager) TabCDPSession(browserID string, tabID int) (CDPSession, error) {
	return withInstance(m, browserID, func(inst *instance) (CDPSession, error) {
		return inst.getCDPSession(tabID)
	})
}

func (m *Manager) withReload(inst *instance, result map[string]any, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	extID, err := inst.reloadUserscriptExtension()
	if err != nil {
		return nil, err
	}
	if extID == "" {
		result["extension_id"] = nil
	} else {
		result["extension_id"] = extID
	}
	return result, nil
}

// See ADR-0010.
func (m *Manager) wrapAdd(browserID, name, expr string, install func(string, string, string, string) (map[string]any, string, error)) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		result, script, err := install(m.dataDir, inst.browserID, name, expr)
		if err != nil {
			return nil, err
		}
		if _, err := inst.reloadUserscriptExtension(); err != nil {
			return nil, err
		}
		if live := inst.liveAttachWrap(name, script); len(live) > 0 {
			result["live"] = live
		}
		return result, nil
	})
}

func (m *Manager) WrapCallsAdd(browserID, name, expr string) (map[string]any, error) {
	return m.wrapAdd(browserID, name, expr, dynamic.InstallCall)
}

func (m *Manager) WrapAccessAdd(browserID, name, expr string) (map[string]any, error) {
	return m.wrapAdd(browserID, name, expr, dynamic.InstallAccess)
}

// See ADR-0010.
func (m *Manager) WrapList(browserID string) ([]map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) ([]map[string]any, error) {
		return dynamic.ListWraps(m.dataDir, inst.browserID), nil
	})
}

// See ADR-0010.
func (m *Manager) WrapRemove(browserID, name string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		result, err := dynamic.RemoveWrap(m.dataDir, inst.browserID, name)
		if err != nil {
			return nil, &errs.BrowserOperationError{Msg: err.Error()}
		}
		if _, err := inst.reloadUserscriptExtension(); err != nil {
			return nil, err
		}
		return result, nil
	})
}

func (m *Manager) WrapDump(browserID string, tabID int, opts DumpOptions) (any, error) {
	return withInstance(m, browserID, func(inst *instance) (any, error) {
		return inst.wrapDump(tabID, opts)
	})
}

func (m *Manager) WrapClear(browserID string, tabID int) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.wrapClear(tabID)
	})
}

// See ADR-0004.
func (m *Manager) LogpointAdd(browserID string, tabID int, opts dynamic.LogpointAddOptions) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.logpointAdd(tabID, opts)
	})
}

func (m *Manager) LogpointList(browserID string, tabID int) ([]map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) ([]map[string]any, error) {
		return inst.logpointList(tabID)
	})
}

func (m *Manager) LogpointRemove(browserID string, tabID int, lpID string) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.logpointRemove(tabID, lpID)
	})
}

func (m *Manager) LogpointDump(browserID string, tabID int, opts DumpOptions) (any, error) {
	return withInstance(m, browserID, func(inst *instance) (any, error) {
		return inst.logpointDump(tabID, opts)
	})
}

func (m *Manager) LogpointClear(browserID string, tabID int) (map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) (map[string]any, error) {
		return inst.logpointClear(tabID)
	})
}

func (m *Manager) ScriptsList(browserID string, tabID int, urlFilter string, includeInternal bool) ([]map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) ([]map[string]any, error) {
		return inst.scriptsList(tabID, urlFilter, includeInternal)
	})
}

func (m *Manager) ScriptSearch(browserID string, tabID int, opts dynamic.ScriptSearchOptions) ([]map[string]any, error) {
	return withInstance(m, browserID, func(inst *instance) ([]map[string]any, error) {
		return inst.scriptSearch(tabID, opts)
	})
}
