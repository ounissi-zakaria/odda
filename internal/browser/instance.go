package browser

import (
	"context"
	"errors"
	"fmt"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/pyregex"
)

// See ADR-0022.
type dialogEntry struct {
	typ, message, defaultValue string
	page                       Page
	id                         string
	probe                      *probeHandle
}

// See ADR-0064.
type fileChooserEntry struct {
	id       string
	multiple bool
	accept   string
	page     Page
	seq      uint64
}

type probeHandle struct{ done chan struct{} }

type logpoint struct {
	id, cdpID, url, expr, when string
	line, col                  int
	includeStack               bool
}

type recordStore struct {
	records []emittedRecord
	byID    map[string]int
}

type emittedRecord struct {
	docID   string
	pageURL string
	data    map[string]any
}

type displayHandle interface {
	Display() string
	VNCURL() string
	NoVNCURL() string
	Env() map[string]string
	Close() error
}

// See ADR-0063.
type instance struct {
	mu                   sync.Mutex
	browserID            string
	ctx                  Context
	display              displayHandle
	proxyURL             string
	dataDir              string
	lastUsed             time.Time
	inFlight             int
	closing              bool
	nextTabID            int
	tabs                 map[int]Page
	cdpSessions          map[int]CDPSession
	scriptMaps           map[int]map[string]dynamic.ScriptInfo
	coverageRecording    map[int]bool
	coverageAccumulators map[int]*dynamic.Accumulator
	logpoints            map[int][]logpoint
	logpointCounter      int
	wrapHistory          map[int]*recordStore
	logpointHistory      map[int]*recordStore
	snapshotBaselines    map[int]map[int]string
	browserCDP           CDPSession
	extensionID          string
	dialogs              map[int]*dialogEntry
	dialogWaiters        map[int][]chan struct{}
	fileChoosers         map[int]*fileChooserEntry
	fileChooserSeqs      map[int]uint64
}

func newInstance(browserID string, ctx Context, disp displayHandle, proxyURL, dataDir string) *instance {
	in := &instance{
		browserID: browserID, ctx: ctx, display: disp, proxyURL: proxyURL, dataDir: dataDir,
		nextTabID: 1, lastUsed: time.Now(),
		tabs: map[int]Page{}, cdpSessions: map[int]CDPSession{}, scriptMaps: map[int]map[string]dynamic.ScriptInfo{},
		coverageRecording: map[int]bool{}, coverageAccumulators: map[int]*dynamic.Accumulator{},
		logpoints: map[int][]logpoint{}, wrapHistory: map[int]*recordStore{},
		logpointHistory: map[int]*recordStore{}, snapshotBaselines: map[int]map[int]string{},
		dialogs: map[int]*dialogEntry{}, dialogWaiters: map[int][]chan struct{}{},
		fileChoosers: map[int]*fileChooserEntry{}, fileChooserSeqs: map[int]uint64{},
	}
	ctx.OnPage(in.onContextPage)
	return in
}

// See ADR-0063.
func (in *instance) enter() {
	in.mu.Lock()
	in.lastUsed = time.Now()
	in.inFlight++
	in.mu.Unlock()
}

func (in *instance) leave() {
	in.mu.Lock()
	in.inFlight--
	in.lastUsed = time.Now()
	in.mu.Unlock()
}

func (in *instance) onContextPage(page Page) {
	in.claimPage(page)
}

func (in *instance) claimPage(page Page) int {
	in.mu.Lock()
	defer in.mu.Unlock()
	for tabID, p := range in.tabs {
		if p == page {
			return tabID
		}
	}
	tabID := in.nextTabID
	in.nextTabID++
	in.tabs[tabID] = page
	in.scriptMaps[tabID] = map[string]dynamic.ScriptInfo{}
	page.On("framenavigated", func(params map[string]any) { in.onFrameNavigated(tabID, params) })
	page.On("close", func(map[string]any) { in.onPageClose(tabID) })
	page.On("dialog", func(params map[string]any) { in.onDialogOpen(tabID, params) })
	page.On("filechooser", func(params map[string]any) { in.onFileChooserOpen(tabID, params) })
	go in.setupCDPSession(tabID, page)
	return tabID
}

func (in *instance) onFrameNavigated(tabID int, params map[string]any) {
	in.mu.Lock()
	defer in.mu.Unlock()
	delete(in.snapshotBaselines, tabID)
	if params["parentFrame"] == nil {
		delete(in.fileChoosers, tabID)
		if sm := in.scriptMaps[tabID]; sm != nil {
			clear(sm)
		}
	}
}

func (in *instance) onPageClose(tabID int) {
	in.mu.Lock()
	cdp := in.cdpSessions[tabID]
	delete(in.cdpSessions, tabID)
	delete(in.dialogs, tabID)
	delete(in.dialogWaiters, tabID)
	delete(in.fileChoosers, tabID)
	delete(in.fileChooserSeqs, tabID)
	delete(in.tabs, tabID)
	delete(in.scriptMaps, tabID)
	delete(in.coverageRecording, tabID)
	delete(in.coverageAccumulators, tabID)
	delete(in.snapshotBaselines, tabID)
	delete(in.logpoints, tabID)
	delete(in.wrapHistory, tabID)
	delete(in.logpointHistory, tabID)
	in.mu.Unlock()
	if cdp != nil {
		go func() { _ = cdp.Detach() }()
	}
}

func (in *instance) setupCDPSession(tabID int, page Page) {
	cdp, err := in.ctx.NewCDPSession(page)
	if err != nil {
		log.Printf("Failed to set up CDP session for tab %d: %v", tabID, err)
		return
	}
	in.mu.Lock()
	scriptMap := in.scriptMaps[tabID]
	if scriptMap == nil {
		scriptMap = map[string]dynamic.ScriptInfo{}
		in.scriptMaps[tabID] = scriptMap
	}
	in.mu.Unlock()
	cdp.On("Debugger.scriptParsed", func(ev map[string]any) {
		id, _ := ev["scriptId"].(string)
		url, _ := ev["url"].(string)
		info := dynamic.ScriptInfo{
			ScriptID:    id,
			URL:         url,
			StartLine:   toInt(ev["startLine"]),
			StartColumn: toInt(ev["startColumn"]),
			EndLine:     toInt(ev["endLine"]),
			EndColumn:   toInt(ev["endColumn"]),
			Length:      toInt(ev["length"]),
		}
		in.mu.Lock()
		scriptMap[id] = info
		in.mu.Unlock()
	})
	if _, err := cdp.Send("Debugger.enable", map[string]any{}); err != nil {
		log.Printf("Failed to set up CDP session for tab %d: %v", tabID, err)
		return
	}
	in.mu.Lock()
	in.cdpSessions[tabID] = cdp
	in.mu.Unlock()
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

func (in *instance) scriptMapSnapshot(tabID int) map[string]dynamic.ScriptInfo {
	in.mu.Lock()
	defer in.mu.Unlock()
	snapshot := map[string]dynamic.ScriptInfo{}
	for k, v := range in.scriptMaps[tabID] {
		snapshot[k] = v
	}
	return snapshot
}

func (in *instance) getCDPSession(tabID int) (CDPSession, error) {
	if _, err := in.requireTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	cdp, page := in.cdpSessions[tabID], in.tabs[tabID]
	in.mu.Unlock()
	if cdp == nil {
		in.setupCDPSession(tabID, page)
		in.mu.Lock()
		cdp = in.cdpSessions[tabID]
		in.mu.Unlock()
		if cdp == nil {
			return nil, errs.Browser("Failed to set up CDP session for tab %d.", tabID)
		}
	}
	return cdp, nil
}

func (in *instance) requireTab(tabID int) (Page, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	page := in.tabs[tabID]
	if page == nil || page.IsClosed() {
		delete(in.tabs, tabID)
		return nil, errs.Browser("Tab %d not found in browser %s.", tabID, in.browserID)
	}
	return page, nil
}

// See ADR-0022.
func (in *instance) rejectIfDialog(tabID int) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if entry := in.dialogs[tabID]; entry != nil {
		return errs.Browser("Tab %d has an open %s dialog (%s) — handle it with dialog_handle, then retry this call.",
			tabID, entry.typ, pyjson.Repr(entry.message))
	}
	return nil
}

func (in *instance) requireReadyTab(tabID int) (Page, error) {
	page, err := in.requireTab(tabID)
	if err != nil {
		return nil, err
	}
	return page, in.rejectIfDialog(tabID)
}

func isTargetClosedError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "target closed") || strings.Contains(msg, "has been closed")
}

func isDialogAlreadyClosedError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no dialog is showing") || strings.Contains(msg, "already handled") ||
		strings.Contains(msg, "cannot accept dialog")
}

func isDetachedFileChooserError(err error) bool {
	var de *driverError
	if errors.As(err, &de) && de.Name == "DetachedFileChooserError" {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no longer connected") || strings.Contains(msg, "no longer active")
}

// See ADR-0064.
func (in *instance) onFileChooserOpen(tabID int, params map[string]any) {
	in.mu.Lock()
	defer in.mu.Unlock()
	page := in.tabs[tabID]
	if page == nil || page.IsClosed() {
		return
	}
	id, _ := params["id"].(string)
	if id == "" {
		return
	}
	multiple, _ := params["multiple"].(bool)
	accept, _ := params["accept"].(string)
	in.fileChooserSeqs[tabID]++
	in.fileChoosers[tabID] = &fileChooserEntry{
		id: id, multiple: multiple, accept: accept, page: page, seq: in.fileChooserSeqs[tabID],
	}
}

func (in *instance) fileChooserSeq(tabID int) uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.fileChooserSeqs[tabID]
}

func (in *instance) fileChooserSince(tabID int, before uint64) map[string]any {
	in.mu.Lock()
	defer in.mu.Unlock()
	entry := in.fileChoosers[tabID]
	if entry == nil || entry.seq <= before {
		return nil
	}
	out := map[string]any{"multiple": entry.multiple}
	if entry.accept != "" {
		out["accept"] = entry.accept
	}
	return out
}

func (in *instance) attachFileChooser(tabID int, before uint64, res map[string]any) {
	if _, hasDialog := res["dialog"]; hasDialog {
		return
	}
	if fc := in.fileChooserSince(tabID, before); fc != nil {
		res["file_chooser"] = fc
	}
}

// See ADR-0022.
type driverError struct {
	Name, Message string
	err           error
}

func (e *driverError) Error() string { return e.Message }
func (e *driverError) Unwrap() error { return e.err }

func isTimeoutError(err error) bool {
	if strings.Contains(strings.ToLower(err.Error()), "timeout") {
		return true
	}
	var de *driverError
	return errors.As(err, &de) && strings.Contains(de.Name, "Timeout")
}

func (in *instance) runAction(tabID int, verb string, action func() (any, error), convert func(error) error) (any, error) {
	v, err := action()
	if err == nil {
		return v, nil
	}
	if isTargetClosedError(err) {
		in.onPageClose(tabID)
		return nil, errs.Browser("Tab %d closed during %s.", tabID, verb)
	}
	if convert != nil {
		if converted := convert(err); converted != nil {
			return nil, converted
		}
	}
	return nil, err
}

// See ADR-0022.
func (in *instance) onDialogOpen(tabID int, params map[string]any) {
	in.mu.Lock()
	defer in.mu.Unlock()
	str := func(k string) string {
		s, _ := params[k].(string)
		return s
	}
	entry := &dialogEntry{typ: str("type"), message: str("message"), defaultValue: str("defaultValue"), id: str("id")}
	if page := in.tabs[tabID]; page != nil && !page.IsClosed() {
		entry.page = page
		probe := &probeHandle{done: make(chan struct{})}
		entry.probe = probe
		go func() {
			_, _ = page.EvaluateContext(context.Background(), "1")
			close(probe.done)
			in.onProbeDone(tabID, probe)
		}()
	}
	in.dialogs[tabID] = entry
	if waiters := in.dialogWaiters[tabID]; len(waiters) > 0 {
		for _, w := range waiters {
			close(w)
		}
		delete(in.dialogWaiters, tabID)
	}
}

func (in *instance) onProbeDone(tabID int, probe *probeHandle) {
	in.mu.Lock()
	entry := in.dialogs[tabID]
	if entry == nil || entry.probe != probe {
		in.mu.Unlock()
		return
	}
	delete(in.dialogs, tabID)
	in.mu.Unlock()
	if entry.page != nil {
		_ = entry.page.AcceptDialog(entry.id, "")
	}
}

// See ADR-0022.
func (in *instance) raceDialog(tabID int, action func() (any, error)) (bool, any, error) {
	waiter := make(chan struct{})
	in.mu.Lock()
	in.dialogWaiters[tabID] = append(in.dialogWaiters[tabID], waiter)
	in.mu.Unlock()
	defer func() {
		in.mu.Lock()
		waiters := in.dialogWaiters[tabID]
		for i, w := range waiters {
			if w == waiter {
				in.dialogWaiters[tabID] = append(waiters[:i:i], waiters[i+1:]...)
				break
			}
		}
		if len(in.dialogWaiters[tabID]) == 0 {
			delete(in.dialogWaiters, tabID)
		}
		in.mu.Unlock()
	}()
	type result struct {
		v   any
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := action()
		resCh <- result{v, err}
	}()
	won := func() (bool, any, error) {
		in.mu.Lock()
		defer in.mu.Unlock()
		res, err := in.openDialogResult(tabID)
		return true, res, err
	}
	select {
	case <-waiter:
		return won()
	case r := <-resCh:
		select {
		case <-waiter:
			return won()
		default:
			return false, r.v, r.err
		}
	}
}

func (in *instance) dialogDetails(entry *dialogEntry, tabID int) map[string]any {
	return map[string]any{
		"type": entry.typ, "message": entry.message, "default_value": entry.defaultValue, "tab_id": tabID,
	}
}

func (in *instance) openDialogResult(tabID int) (map[string]any, error) {
	entry := in.dialogs[tabID]
	if entry == nil {
		return nil, errs.Browser("Dialog race resolved for tab %d but no dialog is registered — this is a bug in odda's dialog engine.", tabID)
	}
	return map[string]any{"dialog": in.dialogDetails(entry, tabID)}, nil
}

func (in *instance) openDialogs() []map[string]any {
	in.mu.Lock()
	defer in.mu.Unlock()
	tabIDs := make([]int, 0, len(in.dialogs))
	for tabID := range in.dialogs {
		tabIDs = append(tabIDs, tabID)
	}
	sortInts(tabIDs)
	out := []map[string]any{}
	for _, tabID := range tabIDs {
		out = append(out, in.dialogDetails(in.dialogs[tabID], tabID))
	}
	return out
}

// See ADR-0022.
func (in *instance) handleDialog(tabID int, action string, promptText *string) (map[string]any, error) {
	if action != "accept" && action != "dismiss" {
		return nil, errs.Browser("Invalid dialog action %s; use 'accept' or 'dismiss'.", pyjson.Repr(action))
	}
	in.mu.Lock()
	entry := in.dialogs[tabID]
	in.mu.Unlock()
	if entry == nil {
		return nil, errs.Browser("Tab %d in browser %s has no open dialog.", tabID, in.browserID)
	}
	if entry.page == nil {
		return nil, errs.Browser("Tab %d closed while handling its dialog.", tabID)
	}
	beforeFC := in.fileChooserSeq(tabID)
	var err error
	if action == "accept" {
		text := ""
		if promptText != nil {
			text = *promptText
		} else if entry.typ == "prompt" {
			text = entry.defaultValue
		}
		err = entry.page.AcceptDialog(entry.id, text)
	} else {
		err = entry.page.DismissDialog(entry.id)
	}
	if err != nil {
		if isTargetClosedError(err) {
			return nil, errs.Browser("Tab %d closed while handling its dialog.", tabID)
		}
		if isDialogAlreadyClosedError(err) {
			return nil, errs.Browser("Dialog on tab %d was already closed (handled by the user or closed in the browser).", tabID)
		}
		return nil, err
	}
	in.mu.Lock()
	if in.dialogs[tabID] == entry {
		delete(in.dialogs, tabID)
	}
	in.mu.Unlock()
	res := map[string]any{"handled": true, "action": action, "tab_id": tabID}
	if fc := in.fileChooserSince(tabID, beforeFC); fc != nil {
		res["file_chooser"] = fc
	}
	return res, nil
}

func (in *instance) loadUserscriptExtension() (string, error) {
	if in.browserCDP == nil {
		cdp, err := in.ctx.NewBrowserCDPSession()
		if err != nil {
			return "", err
		}
		in.browserCDP = cdp
	}
	extPath, err := dynamic.SyncExtension(in.dataDir, in.browserID)
	if err != nil {
		return "", err
	}
	resp, err := in.browserCDP.Send("Extensions.loadUnpacked", map[string]any{"path": extPath})
	if err != nil {
		log.Printf("Failed to load userscript extension: %v", err)
		return "", nil
	}
	in.extensionID, _ = resp["id"].(string)
	return in.extensionID, nil
}

func (in *instance) reloadUserscriptExtension() (string, error) {
	if in.browserCDP != nil && in.extensionID != "" {
		_, _ = in.browserCDP.Send("Extensions.uninstall", map[string]any{"id": in.extensionID})
		in.extensionID = ""
	}
	return in.loadUserscriptExtension()
}

func (in *instance) listTabs() []map[string]any {
	in.mu.Lock()
	tabIDs := make([]int, 0, len(in.tabs))
	for tabID := range in.tabs {
		tabIDs = append(tabIDs, tabID)
	}
	pages := make(map[int]Page, len(in.tabs))
	for tabID, p := range in.tabs {
		pages[tabID] = p
	}
	in.mu.Unlock()
	sortInts(tabIDs)
	tabs := []map[string]any{}
	for _, tabID := range tabIDs {
		page := pages[tabID]
		if page.IsClosed() {
			continue
		}
		url, _ := page.URL()
		tabs = append(tabs, map[string]any{"tab_id": tabID, "url": url, "title": pageTitleWithin(page, titleTimeout)})
	}
	return tabs
}

// See ADR-0022.
func (in *instance) openTab(url string) (any, error) {
	page, err := in.ctx.NewPage()
	if err != nil {
		return nil, err
	}
	tabID := in.claimPage(page)
	if url == "" {
		return tabID, nil
	}
	won, result, err := in.raceDialog(tabID, func() (any, error) { return nil, page.Goto(url, defaultNavigationTimeout, "load") })
	if err != nil {
		return nil, err
	}
	if won {
		return result, nil
	}
	return tabID, nil
}

func (in *instance) closeTab(tabID int) error {
	page, err := in.requireTab(tabID)
	if err != nil {
		return err
	}
	_ = withTimeout(10*time.Second, page.Close)
	if !page.IsClosed() {
		_ = withTimeout(5*time.Second, page.Close)
	}
	in.onPageClose(tabID)
	return nil
}

func (in *instance) navigate(tabID int, url string, timeout time.Duration, waitUntil string) (map[string]any, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return nil, err
	}
	in.drainDynamicBeforeNavigate(tabID)
	convert := func(exc error) error {
		msg := exc.Error()
		if isTimeoutError(exc) {
			return errs.Browser("Failed to navigate: %s (wait-until `%s`) For SPAs that don't fire `load`, use the `wait_for` tool with a JS expression after navigate to poll for a condition.", msg, waitUntil)
		}
		return errs.Browser("Failed to navigate: %s", msg)
	}
	won, result, err := in.raceDialog(tabID, func() (any, error) {
		return in.runAction(tabID, "navigation", func() (any, error) { return nil, page.Goto(url, timeout, waitUntil) }, convert)
	})
	if err != nil {
		return nil, err
	}
	if won {
		return result.(map[string]any), nil
	}
	return map[string]any{"status": "Navigated to: " + url}, nil
}

// See ADR-0022, ADR-0057, ADR-0064.
func (in *instance) evalJS(tabID int, js string, timeout time.Duration) (any, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	beforeFC := in.fileChooserSeq(tabID)
	won, result, err := in.raceDialog(tabID, func() (any, error) {
		return in.runAction(tabID, "eval", func() (any, error) { return page.EvaluateContext(ctx, js) },
			func(exc error) error {
				if errors.Is(exc, context.DeadlineExceeded) {
					return errs.Browser("Timeout after %gs waiting for the expression to finish (it may still be running in the page)", timeout.Seconds())
				}
				return errs.Browser("JavaScript error: %s", exc)
			})
	})
	if err != nil || won {
		return result, err
	}
	if in.fileChooserSince(tabID, beforeFC) == nil {
		_ = page.SettleFileChooser()
	}
	if fc := in.fileChooserSince(tabID, beforeFC); fc != nil {
		return map[string]any{"result": result, "file_chooser": fc}, nil
	}
	return result, nil
}

// See ADR-0014, ADR-0057.
func (in *instance) waitFor(tabID int, expression string, timeout time.Duration) (any, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return nil, err
	}
	fn := "async () => { try { const v = await (" + expression + "); return v ? v : false; } catch (e) { return false; } }"
	_, result, err := in.raceDialog(tabID, func() (any, error) {
		return in.runAction(tabID, "wait-for", func() (any, error) { return page.WaitForFunction(fn, nil, timeout) },
			func(exc error) error {
				if isTimeoutError(exc) {
					return errs.Browser("Timeout after %gs waiting for expression to become truthy", timeout.Seconds())
				}
				return nil
			})
	})
	return normalize(result), err
}

// See ADR-0028.
func (in *instance) screenshot(tabID int, output string, annotate bool) (string, string, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return "", "", err
	}
	target := output
	if target == "" {
		target = filepath.Join(os.TempDir(), fmt.Sprintf("screenshot_%d.jpeg", time.Now().Unix()))
	} else if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return "", "", err
	}
	type shot struct{ path, legend string }
	res, err := in.runAction(tabID, "screenshot", func() (any, error) {
		if !annotate {
			data, err := page.Screenshot("jpeg")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(target, data, 0o666); err != nil {
				return nil, err
			}
			return shot{target, ""}, nil
		}
		png, err := page.Screenshot("png")
		if err != nil {
			return nil, err
		}
		dsf := 1.0
		if v, err := page.EvaluateContext(context.Background(), "window.devicePixelRatio"); err == nil {
			switch n := v.(type) {
			case float64:
				if n > 0 {
					dsf = n
				}
			case int:
				if n > 0 {
					dsf = float64(n)
				}
			}
		}
		snapshotText, err := page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai", Boxes: true})
		if err != nil {
			return nil, err
		}
		legend, err := drawAnnotations(png, snapshotText, dsf, target)
		if err != nil {
			return nil, err
		}
		return shot{target, legend}, nil
	}, func(exc error) error { return errs.Browser("Screenshot error: %s", exc) })
	if err != nil {
		return "", "", err
	}
	s := res.(shot)
	return s.path, s.legend, nil
}

// See ADR-0026.
func (in *instance) renderSnapshot(tabID int, depth *int, boxes bool) (string, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return "", err
	}
	snapshotError := func(exc error) error { return errs.Browser("Snapshot error: %s", exc) }
	res, err := in.runAction(tabID, "snapshot", func() (any, error) {
		return page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai", Depth: depth, Boxes: boxes})
	}, snapshotError)
	if err != nil {
		return "", err
	}
	text := res.(string)
	if depth == nil || *depth < 1 || MaxContentDepth(splitlines(text)) < *depth {
		return text, nil
	}
	full, err := in.runAction(tabID, "snapshot", func() (any, error) {
		return page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai"})
	}, snapshotError)
	if err != nil {
		return text, nil
	}
	return AnnotateCappedSnapshot(text, full.(string), *depth), nil
}

// See ADR-0026.
func (in *instance) pageSnapshot(tabID int, depth *int, boxes, diff bool) (string, error) {
	text, err := in.renderSnapshot(tabID, depth, boxes)
	if err != nil {
		return "", err
	}
	key := 0
	if depth != nil && *depth >= 1 {
		key = *depth
	}
	in.mu.Lock()
	baselines := in.snapshotBaselines[tabID]
	if baselines == nil {
		baselines = map[int]string{}
		in.snapshotBaselines[tabID] = baselines
	}
	baseline, had := baselines[key]
	baselines[key] = text
	in.mu.Unlock()
	if !diff {
		return text, nil
	}
	if !had {
		return noBaselineNote + "\n" + text, nil
	}
	if d := renderSnapshotDiff(baseline, text); d != "" {
		return d, nil
	}
	return noChanges, nil
}

// See ADR-0026, ADR-0052.
func (in *instance) pageFind(tabID int, pattern *pyregex.Regexp, boxes bool) (string, error) {
	text, err := in.renderSnapshot(tabID, nil, boxes)
	if err != nil {
		return "", err
	}
	return renderFind(text, pattern)
}

func (in *instance) refConvert(ref, verb string, timeout time.Duration) func(error) error {
	return func(exc error) error {
		if isTimeoutError(exc) {
			return errs.Browser("ref %s did not resolve or become actionable within %gs (the element may have been removed, or it may be disabled or covered by an overlay; take a new snapshot if stale)", ref, timeout.Seconds())
		}
		return errs.Browser("%s error: %s", strings.ToUpper(verb[:1])+verb[1:], exc)
	}
}

// See ADR-0022.
func (in *instance) refTool(tabID int, ref, verb string, action func() (any, error), status map[string]any, timeout time.Duration) (map[string]any, error) {
	if _, err := in.requireReadyTab(tabID); err != nil {
		return nil, err
	}
	won, result, err := in.raceDialog(tabID, func() (any, error) {
		return in.runAction(tabID, verb, action, in.refConvert(ref, verb, timeout))
	})
	if err != nil {
		return nil, err
	}
	if won {
		return result.(map[string]any), nil
	}
	return status, nil
}

func (in *instance) element(tabID int, ref string) (Element, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return nil, err
	}
	return page.ElementByRef(ref), nil
}

// See ADR-0064.
func (in *instance) pageClick(tabID int, ref string, timeout time.Duration) (map[string]any, error) {
	el, err := in.element(tabID, ref)
	if err != nil {
		return nil, err
	}
	beforeFC := in.fileChooserSeq(tabID)
	res, err := in.refTool(tabID, ref, "click", func() (any, error) { return nil, el.Click(timeout) },
		map[string]any{"status": "clicked", "ref": ref}, timeout)
	if err != nil {
		return nil, err
	}
	in.attachFileChooser(tabID, beforeFC, res)
	return res, nil
}

const (
	hitTargetHead = "(() => { const el = document.elementFromPoint("
	hitTargetTail = "); if (!el) return null; return el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + (typeof el.className === 'string' && el.className.trim() ? '.' + el.className.trim().split(/\\s+/).join('.') : ''); })()"
)

func hitTargetAt(x, y float64) string {
	return hitTargetHead + strconv.FormatFloat(x, 'f', -1, 64) + ", " + strconv.FormatFloat(y, 'f', -1, 64) + hitTargetTail
}

func (in *instance) coordsTool(page Page, tabID int, x, y float64, verb string, action func() error, status map[string]any) (map[string]any, error) {
	won, result, err := in.raceDialog(tabID, func() (any, error) {
		return in.runAction(tabID, verb, func() (any, error) {
			target, err := page.EvaluateContext(context.Background(), hitTargetAt(x, y))
			if err != nil {
				return nil, err
			}
			status["target"] = target
			return nil, action()
		}, func(exc error) error { return errs.Browser("%s error: %s", strings.ToUpper(verb[:1])+verb[1:], exc) })
	})
	if err != nil {
		return nil, err
	}
	if won {
		return result.(map[string]any), nil
	}
	return status, nil
}

// See ADR-0064.
func (in *instance) pageClickCoords(tabID int, x, y float64) (map[string]any, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return nil, err
	}
	beforeFC := in.fileChooserSeq(tabID)
	res, err := in.coordsTool(page, tabID, x, y, "click", func() error { return page.MouseClick(x, y) },
		map[string]any{"status": "clicked", "x": x, "y": y})
	if err != nil {
		return nil, err
	}
	in.attachFileChooser(tabID, beforeFC, res)
	return res, nil
}

func (in *instance) pageHoverCoords(tabID int, x, y float64) (map[string]any, error) {
	page, err := in.requireReadyTab(tabID)
	if err != nil {
		return nil, err
	}
	return in.coordsTool(page, tabID, x, y, "hover", func() error { return page.MouseMove(x, y) },
		map[string]any{"status": "hovered", "x": x, "y": y})
}

func (in *instance) pageFill(tabID int, ref, value string, timeout time.Duration) (map[string]any, error) {
	el, err := in.element(tabID, ref)
	if err != nil {
		return nil, err
	}
	return in.refTool(tabID, ref, "fill", func() (any, error) { return nil, el.Fill(value, timeout) },
		map[string]any{"status": "filled", "ref": ref}, timeout)
}

func (in *instance) pageHover(tabID int, ref string, timeout time.Duration) (map[string]any, error) {
	el, err := in.element(tabID, ref)
	if err != nil {
		return nil, err
	}
	return in.refTool(tabID, ref, "hover", func() (any, error) { return nil, el.Hover(timeout) },
		map[string]any{"status": "hovered", "ref": ref}, timeout)
}

// See ADR-0064.
func (in *instance) pageUpload(tabID int, ref string, files []string, timeout time.Duration) (map[string]any, error) {
	if ref != "" {
		el, err := in.element(tabID, ref)
		if err != nil {
			return nil, err
		}
		return in.refTool(tabID, ref, "upload", func() (any, error) { return nil, el.SetInputFiles(files, timeout) },
			map[string]any{"status": "uploaded", "ref": ref, "files": files}, timeout)
	}
	if _, err := in.requireReadyTab(tabID); err != nil {
		return nil, err
	}
	in.mu.Lock()
	entry := in.fileChoosers[tabID]
	in.mu.Unlock()
	if entry == nil {
		return nil, errs.Browser("Tab %d has no pending file chooser — pass ref to upload to a file input directly, or click the upload trigger first.", tabID)
	}
	clearEntry := func() {
		in.mu.Lock()
		if in.fileChoosers[tabID] == entry {
			delete(in.fileChoosers, tabID)
		}
		in.mu.Unlock()
	}
	if len(files) == 0 {
		won, result, err := in.raceDialog(tabID, func() (any, error) {
			return in.runAction(tabID, "upload", func() (any, error) {
				return nil, entry.page.CancelFileChooser(entry.id)
			}, func(exc error) error {
				if isDetachedFileChooserError(exc) {
					clearEntry()
					return errs.Browser("Tab %d has no pending file chooser — pass ref to upload to a file input directly, or click the upload trigger first.", tabID)
				}
				return exc
			})
		})
		if err != nil {
			return nil, err
		}
		clearEntry()
		if won {
			return result.(map[string]any), nil
		}
		return map[string]any{"status": "cancelled"}, nil
	}
	won, result, err := in.raceDialog(tabID, func() (any, error) {
		return in.runAction(tabID, "upload", func() (any, error) {
			return nil, entry.page.SetFileChooserFiles(entry.id, files, timeout)
		}, func(exc error) error {
			if isDetachedFileChooserError(exc) {
				clearEntry()
				return errs.Browser("The pending file chooser's file input is no longer in the DOM — click the upload trigger again or pass ref directly.")
			}
			if isTimeoutError(exc) {
				return errs.Browser("Upload timed out after %gs.", timeout.Seconds())
			}
			return errs.Browser("Upload error: %s", exc)
		})
	})
	if err != nil {
		return nil, err
	}
	clearEntry()
	if won {
		return result.(map[string]any), nil
	}
	return map[string]any{"status": "uploaded", "files": files}, nil
}

func (in *instance) close() error {
	in.mu.Lock()
	sessions := map[int]CDPSession{}
	for tabID, cdp := range in.cdpSessions {
		if _, hasDialog := in.dialogs[tabID]; !hasDialog {
			sessions[tabID] = cdp
		}
	}
	in.cdpSessions = map[int]CDPSession{}
	in.tabs = map[int]Page{}
	in.dialogs = map[int]*dialogEntry{}
	in.fileChoosers = map[int]*fileChooserEntry{}
	in.fileChooserSeqs = map[int]uint64{}
	in.scriptMaps = map[int]map[string]dynamic.ScriptInfo{}
	in.wrapHistory = map[int]*recordStore{}
	in.logpointHistory = map[int]*recordStore{}
	ctx := in.ctx
	in.mu.Unlock()
	for _, cdp := range sessions {
		_ = withTimeout(5*time.Second, cdp.Detach)
	}
	closed := false
	if ctx != nil {
		closed = withTimeout(15*time.Second, ctx.Close) == nil
		if !closed && in.display != nil {
			_ = in.display.Close()
			closed = withTimeout(10*time.Second, ctx.Close) == nil
		}
	}
	if in.display != nil {
		_ = in.display.Close()
		in.display = nil
	}
	return nil
}

const titleTimeout = 2 * time.Second

func pageTitleWithin(page Page, d time.Duration) string {
	done := make(chan string, 1)
	go func() {
		title, _ := page.Title()
		done <- title
	}()
	select {
	case title := <-done:
		return title
	case <-time.After(d):
		return ""
	}
}

func withTimeout(d time.Duration, f func() error) error {
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		return errors.New("timeout")
	}
}
