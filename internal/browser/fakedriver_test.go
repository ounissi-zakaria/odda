package browser

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strconv"
	"strings"
	"sync"
	"time"
)

type fakeDialogSpec struct {
	typ, message, defaultValue string
}

type fakeFileChooserSpec struct {
	id       string
	multiple bool
	accept   string
}

type fakePage struct {
	mu               sync.Mutex
	ctx              *fakeContext
	url, title       string
	closed           bool
	listeners        map[string][]func(map[string]any)
	window           map[string]any
	titleBlock       chan struct{}
	evalHook         func(ctx context.Context, expr string) (any, error)
	hitTarget        string
	gotoHook         func(url string, timeout time.Duration, waitUntil string) error
	waitHook         func(fn string, timeout time.Duration) (any, error)
	cappedText       string
	fullText         string
	snapshotErr      error
	probeErr         error
	jpegBytes        []byte
	pngBytes         []byte
	dialogOnGoto     *fakeDialogSpec
	dialogOnEval     *fakeDialogSpec
	dialogOnCancel   *fakeDialogSpec
	dialog           *fakeDialogState
	accepted         []string
	dismissed        int
	acceptErr        error
	closeErr         error
	elementErr       error
	mouseErr         error
	actions          []string
	mouse            [][2]float64
	fcOnClick        *fakeFileChooserSpec
	fcOnMouseClick   *fakeFileChooserSpec
	fcOnEval         *fakeFileChooserSpec
	fcOnDialogAccept *fakeFileChooserSpec
	fcSetErr         error
	fcCancelErr      error
	fcUploads        []string
	fcCancels        []string
}

type fakeDialogState struct {
	id      string
	unblock chan struct{}
}

func (f *fakePage) emit(event string, params map[string]any) {
	f.mu.Lock()
	handlers := append([]func(map[string]any){}, f.listeners[event]...)
	f.mu.Unlock()
	for _, h := range handlers {
		h(params)
	}
}

func (f *fakePage) emitFileChooser(spec *fakeFileChooserSpec) {
	params := map[string]any{"id": spec.id, "multiple": spec.multiple}
	if spec.accept != "" {
		params["accept"] = spec.accept
	}
	f.emit("filechooser", params)
}

func (f *fakePage) openDialog(spec *fakeDialogSpec) {
	f.mu.Lock()
	st := &fakeDialogState{id: spec.typ + "-1", unblock: make(chan struct{})}
	f.dialog = st
	f.mu.Unlock()
	f.emit("dialog", map[string]any{"id": st.id, "type": spec.typ, "message": spec.message, "defaultValue": spec.defaultValue})
	<-st.unblock
}

func (f *fakePage) acceptedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.accepted...)
}

func (f *fakePage) userCloseDialog() {
	f.mu.Lock()
	st := f.dialog
	f.mu.Unlock()
	if st != nil {
		close(st.unblock)
	}
}

func (f *fakePage) URL() (string, error) { return f.url, nil }

func (f *fakePage) Title() (string, error) {
	if f.titleBlock != nil {
		<-f.titleBlock
	}
	return f.title, nil
}

func (f *fakePage) IsClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakePage) Close() error {
	f.mu.Lock()
	if f.closeErr != nil {
		err := f.closeErr
		f.mu.Unlock()
		return err
	}
	already := f.closed
	f.closed = true
	f.mu.Unlock()
	if !already {
		f.emit("close", map[string]any{})
	}
	return nil
}

func (f *fakePage) Goto(url string, timeout time.Duration, waitUntil string) error {
	f.mu.Lock()
	f.actions = append(f.actions, "goto "+url)
	f.url = url
	spec := f.dialogOnGoto
	f.dialogOnGoto = nil
	f.mu.Unlock()
	if spec != nil {
		f.openDialog(spec)
	}
	if f.gotoHook != nil {
		return f.gotoHook(url, timeout, waitUntil)
	}
	return nil
}

func (f *fakePage) EvaluateContext(ctx context.Context, expression string) (any, error) {
	f.mu.Lock()
	st := f.dialog
	win := f.window
	hook := f.evalHook
	if coords, ok := strings.CutPrefix(expression, hitTargetHead); ok {
		if coords, _, ok := strings.Cut(coords, hitTargetTail); ok {
			f.actions = append(f.actions, "hit "+coords)
			f.mu.Unlock()
			return f.hitTarget, nil
		}
	}
	f.actions = append(f.actions, "eval "+expression)
	if expression == "1" {
		f.mu.Unlock()
		if st != nil {
			<-st.unblock
		}
		return 1, nil
	}
	spec := f.dialogOnEval
	f.dialogOnEval = nil
	fcSpec := f.fcOnEval
	f.fcOnEval = nil
	f.mu.Unlock()
	if fcSpec != nil {
		f.emitFileChooser(fcSpec)
	}
	if expression == "1 + 1" {
		return float64(2), nil
	}
	if spec != nil {
		f.openDialog(spec)
	}
	if expression == "window.devicePixelRatio" {
		if v, ok := win["__dsf__"].(float64); ok {
			return v, nil
		}
		return 1, nil
	}
	if expression == "typeof window.__oddaWrap === 'undefined' ? [] : window.__oddaWrap" {
		return win["__oddaWrap"], nil
	}
	if expression == "typeof window.__oddaWrap === 'undefined' ? 0 : window.__oddaWrap.length" {
		if rows, ok := win["__oddaWrap"].([]any); ok {
			return float64(len(rows)), nil
		}
		return 0, nil
	}
	if strings.HasPrefix(expression, "window.__oddaWrap = []") {
		f.mu.Lock()
		f.window["__oddaWrap"] = []any{}
		f.mu.Unlock()
		return nil, nil
	}
	if expression == "typeof window.__oddaDocID === 'string' ? window.__oddaDocID : ''" {
		if id, ok := win["__oddaDocID"].(string); ok {
			return id, nil
		}
		return "", nil
	}
	if expression == "typeof window.__oddaLogpoint === 'undefined' ? [] : window.__oddaLogpoint" {
		return win["__oddaLogpoint"], nil
	}
	if expression == "typeof window.__oddaLogpoint === 'undefined' ? 0 : window.__oddaLogpoint.length" {
		if rows, ok := win["__oddaLogpoint"].([]any); ok {
			return float64(len(rows)), nil
		}
		return 0, nil
	}
	if strings.HasPrefix(expression, "window.__oddaLogpoint = []") {
		f.mu.Lock()
		f.window["__oddaLogpoint"] = []any{}
		f.mu.Unlock()
		return nil, nil
	}
	if hook != nil {
		return hook(ctx, expression)
	}
	return nil, nil
}

func (f *fakePage) WaitForFunction(fn string, arg any, timeout time.Duration) (any, error) {
	if f.waitHook != nil {
		return f.waitHook(fn, timeout)
	}
	return nil, nil
}

func (f *fakePage) Screenshot(otype string) ([]byte, error) {
	if otype == "jpeg" {
		return f.jpegBytes, nil
	}
	return f.pngBytes, nil
}

func (f *fakePage) setSnapshot(capped, full string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cappedText, f.fullText, f.probeErr = capped, full, err
}

func (f *fakePage) AriaSnapshot(o AriaSnapshotOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snapshotErr != nil {
		return "", f.snapshotErr
	}
	if o.Depth == nil && f.probeErr != nil {
		return "", f.probeErr
	}
	if o.Depth != nil && *o.Depth >= 1 && f.cappedText != "" && *o.Depth < MaxContentDepth(splitlines(f.fullText)) {
		return f.cappedText, nil
	}
	return f.fullText, nil
}

func (f *fakePage) MouseClick(x, y float64) error {
	f.mu.Lock()
	f.actions = append(f.actions, "click")
	f.mouse = append(f.mouse, [2]float64{x, y})
	err := f.mouseErr
	fcSpec := f.fcOnMouseClick
	f.fcOnMouseClick = nil
	f.mu.Unlock()
	if err == nil && fcSpec != nil {
		f.emitFileChooser(fcSpec)
	}
	return err
}

func (f *fakePage) MouseMove(x, y float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, "move")
	f.mouse = append(f.mouse, [2]float64{x, y})
	return f.mouseErr
}

func (f *fakePage) ElementByRef(ref string) Element { return &fakeElement{page: f, ref: ref} }

func (f *fakePage) On(event string, fn func(params map[string]any)) (off func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listeners == nil {
		f.listeners = map[string][]func(map[string]any){}
	}
	f.listeners[event] = append(f.listeners[event], fn)
	return func() {}
}

func (f *fakePage) AcceptDialog(id string, promptText string) error {
	f.mu.Lock()
	f.accepted = append(f.accepted, id+":"+promptText)
	st := f.dialog
	err := f.acceptErr
	fcSpec := f.fcOnDialogAccept
	f.fcOnDialogAccept = nil
	if err == nil && st != nil && st.id == id {
		f.dialog = nil
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	unblockDialog(st)
	if fcSpec != nil {
		f.emitFileChooser(fcSpec)
	}
	return nil
}

func unblockDialog(st *fakeDialogState) {
	if st != nil {
		select {
		case <-st.unblock:
		default:
			close(st.unblock)
		}
	}
}

func (f *fakePage) DismissDialog(id string) error {
	f.mu.Lock()
	f.dismissed++
	st := f.dialog
	if st != nil && st.id == id {
		f.dialog = nil
	}
	f.mu.Unlock()
	if st != nil {
		select {
		case <-st.unblock:
		default:
			close(st.unblock)
		}
	}
	return nil
}

func (f *fakePage) SetFileChooserFiles(id string, files []string, timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fcSetErr != nil {
		return f.fcSetErr
	}
	f.fcUploads = append(f.fcUploads, id+":"+strings.Join(files, ","))
	return nil
}

func (f *fakePage) CancelFileChooser(id string) error {
	f.mu.Lock()
	err := f.fcCancelErr
	spec := f.dialogOnCancel
	f.dialogOnCancel = nil
	if err == nil {
		f.fcCancels = append(f.fcCancels, id)
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if spec != nil {
		f.openDialog(spec)
	}
	return nil
}

func (f *fakePage) SettleFileChooser() error { return nil }

type fakeElement struct {
	page *fakePage
	ref  string
}

func (e *fakeElement) Click(timeout time.Duration) error {
	e.page.mu.Lock()
	e.page.actions = append(e.page.actions, "element click "+e.ref)
	err := e.page.elementErr
	fcSpec := e.page.fcOnClick
	e.page.fcOnClick = nil
	e.page.mu.Unlock()
	if err == nil && fcSpec != nil {
		e.page.emitFileChooser(fcSpec)
	}
	return err
}

func (e *fakeElement) Fill(value string, timeout time.Duration) error {
	e.page.mu.Lock()
	defer e.page.mu.Unlock()
	e.page.actions = append(e.page.actions, "element fill "+e.ref+" "+value)
	return e.page.elementErr
}

func (e *fakeElement) Hover(timeout time.Duration) error {
	e.page.mu.Lock()
	defer e.page.mu.Unlock()
	e.page.actions = append(e.page.actions, "element hover "+e.ref)
	return e.page.elementErr
}

func (e *fakeElement) SetInputFiles(files []string, timeout time.Duration) error {
	e.page.mu.Lock()
	defer e.page.mu.Unlock()
	e.page.actions = append(e.page.actions, "element upload "+e.ref)
	return e.page.elementErr
}

type fakeCDP struct {
	mu          sync.Mutex
	page        *fakePage
	sent        []string
	params      []map[string]any
	responses   map[string]func(map[string]any) (map[string]any, error)
	handlers    map[string][]func(map[string]any)
	detached    bool
	browser     bool
	loadedPaths []string
}

func (c *fakeCDP) Send(method string, params map[string]any) (map[string]any, error) {
	c.mu.Lock()
	c.sent = append(c.sent, method)
	c.params = append(c.params, params)
	c.mu.Unlock()
	if c.browser {
		switch method {
		case "Extensions.loadUnpacked":
			c.mu.Lock()
			c.loadedPaths = append(c.loadedPaths, params["path"].(string))
			n := len(c.loadedPaths)
			c.mu.Unlock()
			return map[string]any{"id": "ext-" + string(rune('0'+n))}, nil
		case "Extensions.uninstall":
			return map[string]any{}, nil
		}
	}
	c.mu.Lock()
	handler := c.responses[method]
	c.mu.Unlock()
	if handler != nil {
		return handler(params)
	}
	return map[string]any{}, nil
}

func (c *fakeCDP) On(event string, fn func(params map[string]any)) (off func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handlers == nil {
		c.handlers = map[string][]func(map[string]any){}
	}
	c.handlers[event] = append(c.handlers[event], fn)
	return func() {}
}

func (c *fakeCDP) emit(event string, params map[string]any) {
	c.mu.Lock()
	handlers := append([]func(map[string]any){}, c.handlers[event]...)
	c.mu.Unlock()
	for _, h := range handlers {
		h(params)
	}
}

func (c *fakeCDP) Detach() error {
	c.mu.Lock()
	c.detached = true
	c.mu.Unlock()
	return nil
}

func (c *fakeCDP) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.sent...)
}

func (c *fakeCDP) paramsFor(method string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, m := range c.sent {
		if m == method {
			return c.params[i]
		}
	}
	return nil
}

type fakeContext struct {
	mu           sync.Mutex
	driver       *fakeDriver
	pages        []*fakePage
	pageHandlers []func(Page)
	cookies      []Cookie
	closeErr     error
	closed       bool
	browserCDP   *fakeCDP
	sessions     []*fakeCDP
	newPageErr   error
	pagesErr     error
	cookieErr    error
	clearCalls   []ClearCookiesOptions
	added        []Cookie
	nextPage     func(*fakePage)
}

func (c *fakeContext) newPage() *fakePage {
	p := &fakePage{ctx: c, window: map[string]any{}, jpegBytes: tinyJPEG(), pngBytes: blankPNG(64, 32)}
	c.mu.Lock()
	c.pages = append(c.pages, p)
	handlers := append([]func(Page){}, c.pageHandlers...)
	next := c.nextPage
	c.mu.Unlock()
	if next != nil {
		next(p)
	}
	for _, h := range handlers {
		h(p)
	}
	return p
}

func (c *fakeContext) Close() error {
	c.mu.Lock()
	c.closed = true
	err := c.closeErr
	pages := append([]*fakePage{}, c.pages...)
	c.mu.Unlock()
	for _, p := range pages {
		_ = p.Close()
	}
	return err
}

func (c *fakeContext) NewPage() (Page, error) {
	if c.newPageErr != nil {
		return nil, c.newPageErr
	}
	return c.newPage(), nil
}

func (c *fakeContext) Pages() ([]Page, error) {
	if c.pagesErr != nil {
		return nil, c.pagesErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	pages := make([]Page, len(c.pages))
	for i, p := range c.pages {
		pages[i] = p
	}
	return pages, nil
}

func (c *fakeContext) OnPage(fn func(Page)) (off func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pageHandlers = append(c.pageHandlers, fn)
	return func() {}
}

func (c *fakeContext) NewCDPSession(p Page) (CDPSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &fakeCDP{page: p.(*fakePage)}
	c.sessions = append(c.sessions, s)
	return s, nil
}

func (c *fakeContext) NewBrowserCDPSession() (CDPSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.browserCDP == nil {
		c.browserCDP = &fakeCDP{browser: true}
	}
	return c.browserCDP, nil
}

func (c *fakeContext) Cookies(urls ...string) ([]Cookie, error) {
	if c.cookieErr != nil {
		return nil, c.cookieErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(urls) == 0 {
		return append([]Cookie{}, c.cookies...), nil
	}
	out := []Cookie{}
	for _, ck := range c.cookies {
		if ck.URL == urls[0] || ck.Domain != "" {
			out = append(out, ck)
		}
	}
	return out, nil
}

func (c *fakeContext) ClearCookies(opts ClearCookiesOptions) error {
	if c.cookieErr != nil {
		return c.cookieErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearCalls = append(c.clearCalls, opts)
	kept := []Cookie{}
	for _, ck := range c.cookies {
		if (opts.Name == "" || ck.Name == opts.Name) && (opts.Domain == "" || ck.Domain == opts.Domain) && (opts.Path == "" || ck.Path == opts.Path) {
			continue
		}
		kept = append(kept, ck)
	}
	c.cookies = kept
	return nil
}

func (c *fakeContext) AddCookies(cookies []Cookie) error {
	if c.cookieErr != nil {
		return c.cookieErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.added = append(c.added, cookies...)
	c.cookies = append(c.cookies, cookies...)
	return nil
}

type fakeDriver struct {
	mu        sync.Mutex
	launches  []LaunchOptions
	launchErr error
	contexts  []*fakeContext
	cookieErr error
}

func (d *fakeDriver) LaunchPersistentContext(ctx context.Context, o LaunchOptions) (Context, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.launches = append(d.launches, o)
	if d.launchErr != nil {
		return nil, d.launchErr
	}
	c := &fakeContext{driver: d, cookieErr: d.cookieErr}
	d.contexts = append(d.contexts, c)
	c.newPage()
	return c, nil
}

func (d *fakeDriver) lastContext() *fakeContext {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.contexts[len(d.contexts)-1]
}

type fakeDisplay struct {
	mu     sync.Mutex
	closed int
}

func (f *fakeDisplay) Display() string { return ":42" }
func (f *fakeDisplay) VNCURL() string  { return "vnc://127.0.0.1:5901" }
func (f *fakeDisplay) NoVNCURL() string {
	return "http://127.0.0.1:6080/vnc.html"
}
func (f *fakeDisplay) Env() map[string]string { return map[string]string{"DISPLAY": ":42"} }
func (f *fakeDisplay) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	return nil
}

type fakeProxy struct {
	mu         sync.Mutex
	listened   []string
	unlistened []string
	listenErr  error
	next       int
	noCA       bool
}

func (p *fakeProxy) Listen(browserID string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.listenErr != nil {
		return "", p.listenErr
	}
	p.listened = append(p.listened, browserID)
	p.next++
	return "http://127.0.0.1:" + strconv.Itoa(8000+p.next), nil
}

func (p *fakeProxy) Unlisten(url string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unlistened = append(p.unlistened, url)
	return nil
}

const fakeCASPKIHash = "ZmFrZQ=="

func (p *fakeProxy) CASPKIHash() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.noCA {
		return ""
	}
	return fakeCASPKIHash
}

func blankPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func tinyJPEG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{200, 200, 200, 255})
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, nil)
	return buf.Bytes()
}
