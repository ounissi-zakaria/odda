package driver

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ounissi-zakaria/odda/internal/driverjs"
)

const (
	protocolVersion    = 1
	startupTimeout     = 30 * time.Second
	shutdownTimeout    = 15 * time.Second
	stderrDrainTimeout = 2 * time.Second
	stderrTailSize     = 8192
	embedDir           = "driverjs"
	shimName           = "shim.js"
)

var errDriverExited = errors.New("driver: node process exited")

type Error struct {
	Name    string
	Message string
}

func (e *Error) Error() string { return e.Message }

type rpcError struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

type rpcMessage struct {
	ID     *int64          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

type rpcRequest struct {
	ID     int64  `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type logTail struct {
	mu   sync.Mutex
	buf  []byte
	done chan struct{}
}

func newLogTail() *logTail {
	return &logTail{done: make(chan struct{})}
}

func (l *logTail) copy(r io.Reader) {
	defer close(l.done)
	chunk := make([]byte, 4096)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			l.mu.Lock()
			l.buf = append(l.buf, chunk[:n]...)
			if len(l.buf) > stderrTailSize {
				l.buf = append([]byte(nil), l.buf[len(l.buf)-stderrTailSize:]...)
			}
			l.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (l *logTail) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.buf)
}

type Client struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	enc   *json.Encoder
	tail  *logTail

	writeMu sync.Mutex

	mu      sync.Mutex
	pending map[int64]chan *rpcMessage
	dead    error

	nextID atomic.Int64

	regMu    sync.Mutex
	contexts map[int64]*Context
	pages    map[int64]*Page
	sessions map[int64]*CDPSession
	waitErr  error

	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
	stopWatch func() bool
}

func Start(ctx context.Context) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := materialize()
	if err != nil {
		return nil, err
	}
	node, err := resolveNode(ctx)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(node, filepath.Join(dir, shimName))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("driver: starting node: %w", err)
	}
	tail := newLogTail()
	go tail.copy(stderr)
	enc := json.NewEncoder(stdin)
	enc.SetEscapeHTML(false)
	c := &Client{
		cmd:      cmd,
		stdin:    stdin,
		enc:      enc,
		tail:     tail,
		pending:  map[int64]chan *rpcMessage{},
		contexts: map[int64]*Context{},
		pages:    map[int64]*Page{},
		sessions: map[int64]*CDPSession{},
		done:     make(chan struct{}),
	}
	go c.read(stdout)
	c.stopWatch = context.AfterFunc(ctx, func() { _ = c.Close() })
	helloCtx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()
	var hello struct {
		Protocol int `json:"protocol"`
	}
	err = c.callCtx(helloCtx, "hello", nil, &hello, nil)
	if err == nil && hello.Protocol != protocolVersion {
		err = fmt.Errorf("driver: shim speaks protocol %d, expected %d", hello.Protocol, protocolVersion)
	}
	if err != nil {
		_ = c.cmd.Process.Kill()
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.shutdown() })
	return c.closeErr
}

func (c *Client) shutdown() error {
	if c.stopWatch != nil {
		c.stopWatch()
	}
	c.mu.Lock()
	if c.dead == nil {
		c.dead = errDriverExited
	}
	c.mu.Unlock()
	err := c.stdin.Close()
	if err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("driver: closing stdin: %w", err)
	}
	select {
	case <-c.done:
		return c.waitErr
	case <-time.After(shutdownTimeout):
	}
	_ = c.cmd.Process.Kill()
	<-c.done
	return errors.New("driver: node did not exit in time; killed")
}

func (c *Client) read(r io.Reader) {
	dec := json.NewDecoder(bufio.NewReaderSize(r, 64<<10))
	var cause error
	for {
		var m rpcMessage
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				cause = errDriverExited
			} else {
				cause = fmt.Errorf("driver: protocol: %w", err)
			}
			break
		}
		switch {
		case m.Event != "":
			c.dispatchEvent(m)
		case m.ID != nil:
			c.resolve(*m.ID, &m)
		}
	}
	select {
	case <-c.tail.done:
	case <-time.After(stderrDrainTimeout):
	}
	c.waitErr = c.cmd.Wait()
	c.fail(cause)
}

func (c *Client) fail(cause error) {
	c.mu.Lock()
	if c.dead == nil {
		if tail := c.tail.text(); tail != "" {
			cause = fmt.Errorf("%w: %s", cause, tail)
		}
		c.dead = cause
	}
	pending := c.pending
	c.pending = map[int64]chan *rpcMessage{}
	dead := c.dead
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- &rpcMessage{Error: &rpcError{Name: "DriverError", Message: dead.Error()}}
	}
	close(c.done)
}

func (c *Client) resolve(id int64, m *rpcMessage) {
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- m
	}
}

func (c *Client) send(method string, params any) (<-chan *rpcMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan *rpcMessage, 1)
	c.mu.Lock()
	if c.dead != nil {
		err := c.dead
		c.mu.Unlock()
		return nil, err
	}
	c.pending[id] = ch
	c.mu.Unlock()
	c.writeMu.Lock()
	err := c.enc.Encode(rpcRequest{ID: id, Method: method, Params: params})
	c.writeMu.Unlock()
	if err != nil {
		c.resolve(id, nil)
		c.mu.Lock()
		dead := c.dead
		c.mu.Unlock()
		if dead != nil {
			return nil, dead
		}
		return nil, fmt.Errorf("driver: write: %w", err)
	}
	return ch, nil
}

func decode(m *rpcMessage, out any) error {
	if m == nil {
		return errors.New("driver: request was cancelled")
	}
	if m.Error != nil {
		return &Error{Name: m.Error.Name, Message: m.Error.Message}
	}
	if out == nil || len(m.Result) == 0 || string(m.Result) == "null" {
		return nil
	}
	return json.Unmarshal(m.Result, out)
}

func (c *Client) call(method string, params any, out any) error {
	ch, err := c.send(method, params)
	if err != nil {
		return err
	}
	return decode(<-ch, out)
}

func (c *Client) callCtx(ctx context.Context, method string, params any, out any, late func(json.RawMessage)) error {
	ch, err := c.send(method, params)
	if err != nil {
		return err
	}
	select {
	case m := <-ch:
		return decode(m, out)
	case <-ctx.Done():
		go func() {
			m := <-ch
			if m != nil && m.Error == nil && late != nil {
				late(m.Result)
			}
		}()
		return ctx.Err()
	}
}

func (c *Client) dispatchEvent(m rpcMessage) {
	switch m.Event {
	case "page":
		var e struct {
			Context int64 `json:"context"`
			Page    int64 `json:"page"`
			Closed  bool  `json:"closed"`
		}
		if json.Unmarshal(m.Params, &e) != nil {
			return
		}
		c.regMu.Lock()
		ctx := c.contexts[e.Context]
		c.regMu.Unlock()
		if ctx == nil {
			return
		}
		p := c.pageFor(e.Page, ctx, e.Closed)
		ctx.disp.run(func() { ctx.firePage(p) })
	case "pageClose":
		var e struct {
			Page int64 `json:"page"`
		}
		if json.Unmarshal(m.Params, &e) != nil {
			return
		}
		if p := c.page(e.Page); p != nil {
			p.closed.Store(true)
			p.disp.run(func() {
				p.fire("close", map[string]any{})
				c.forgetPage(e.Page)
			})
		}
	case "pageDialog":
		c.dispatchPageMapEvent(m.Params, "dialog")
	case "pageFileChooser":
		c.dispatchPageMapEvent(m.Params, "filechooser")
	case "pageEvent":
		var e struct {
			Page    int64          `json:"page"`
			Event   string         `json:"event"`
			Payload map[string]any `json:"payload"`
		}
		if json.Unmarshal(m.Params, &e) != nil {
			return
		}
		if p := c.page(e.Page); p != nil {
			p.disp.run(func() { p.fire(e.Event, e.Payload) })
		}
	case "contextClose":
		var e struct {
			Context int64 `json:"context"`
		}
		if json.Unmarshal(m.Params, &e) != nil {
			return
		}
		c.regMu.Lock()
		ctx := c.contexts[e.Context]
		c.regMu.Unlock()
		if ctx != nil {
			ctx.closed.Store(true)
			c.forgetContext(e.Context)
		}
	case "cdpEvent":
		var e struct {
			Session int64          `json:"session"`
			Event   string         `json:"event"`
			Payload map[string]any `json:"payload"`
		}
		if json.Unmarshal(m.Params, &e) != nil {
			return
		}
		c.regMu.Lock()
		s := c.sessions[e.Session]
		c.regMu.Unlock()
		if s != nil {
			s.disp.run(func() { s.fire(e.Event, e.Payload) })
		}
	}
}

func (c *Client) dispatchPageMapEvent(raw json.RawMessage, event string) {
	var e struct {
		Page int64 `json:"page"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	if p := c.page(e.Page); p != nil {
		var params map[string]any
		if json.Unmarshal(raw, &params) != nil {
			return
		}
		delete(params, "page")
		p.disp.run(func() { p.fire(event, params) })
	}
}

func (c *Client) page(id int64) *Page {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	return c.pages[id]
}

func (c *Client) pageFor(id int64, ctx *Context, closed bool) *Page {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	if p, ok := c.pages[id]; ok {
		return p
	}
	p := &Page{c: c, ctx: ctx, id: id}
	p.closed.Store(closed)
	c.pages[id] = p
	return p
}

func (c *Client) sessionFor(id, ctx, page int64) *CDPSession {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	if s, ok := c.sessions[id]; ok {
		return s
	}
	s := &CDPSession{c: c, id: id, ctx: ctx, page: page}
	c.sessions[id] = s
	return s
}

func (c *Client) forgetPage(page int64) {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	delete(c.pages, page)
	if page == 0 {
		return
	}
	for id, s := range c.sessions {
		if s.page == page {
			delete(c.sessions, id)
		}
	}
}

func (c *Client) forgetContext(id int64) {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	delete(c.contexts, id)
	for page, p := range c.pages {
		if p.ctx != nil && p.ctx.id == id {
			delete(c.pages, page)
		}
	}
	for sid, s := range c.sessions {
		if s.ctx == id {
			delete(c.sessions, sid)
		}
	}
}

func (c *Client) forgetSession(id int64) {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	delete(c.sessions, id)
}

type launchRequest struct {
	UserDataDir    string            `json:"userDataDir"`
	ExecutablePath string            `json:"executablePath,omitempty"`
	ProxyServer    string            `json:"proxyServer,omitempty"`
	Args           []string          `json:"args"`
	Env            map[string]string `json:"env,omitempty"`
}

type launchResponse struct {
	Context int64 `json:"context"`
	Pages   []struct {
		Page   int64 `json:"page"`
		Closed bool  `json:"closed"`
	} `json:"pages"`
}

func (c *Client) LaunchPersistentContext(ctx context.Context, o LaunchOptions) (*Context, error) {
	if !filepath.IsAbs(o.UserDataDir) {
		return nil, errors.New("driver: UserDataDir must be absolute")
	}
	req := launchRequest{UserDataDir: o.UserDataDir, ExecutablePath: o.ExecutablePath, ProxyServer: o.ProxyServer, Args: o.Args, Env: o.Env}
	var r launchResponse
	err := c.callCtx(ctx, "launchPersistentContext", req, &r, func(result json.RawMessage) {
		var orphan launchResponse
		if json.Unmarshal(result, &orphan) == nil {
			_ = c.call("contextClose", contextRef{orphan.Context}, nil)
		}
	})
	if err != nil {
		return nil, err
	}
	c.regMu.Lock()
	cc := &Context{c: c, id: r.Context}
	c.contexts[r.Context] = cc
	c.regMu.Unlock()
	for _, pg := range r.Pages {
		c.pageFor(pg.Page, cc, pg.Closed)
	}
	return cc, nil
}

type dispatcher struct {
	mu      sync.Mutex
	queue   []func()
	head    int
	running bool
}

func (d *dispatcher) run(fn func()) {
	d.mu.Lock()
	d.queue = append(d.queue, fn)
	if d.running {
		d.mu.Unlock()
		return
	}
	d.running = true
	d.mu.Unlock()
	go d.drain()
}

func (d *dispatcher) barrier() {
	done := make(chan struct{})
	d.run(func() { close(done) })
	<-done
}

func (d *dispatcher) drain() {
	for {
		d.mu.Lock()
		if d.head == len(d.queue) {
			d.queue, d.head, d.running = nil, 0, false
			d.mu.Unlock()
			return
		}
		fn := d.queue[d.head]
		d.head++
		d.mu.Unlock()
		fn()
	}
}

type callback struct {
	fn func(map[string]any)
}

type emitters struct {
	mu  sync.Mutex
	cbs map[string][]*callback
}

func (e *emitters) on(event string, fn func(map[string]any)) func() {
	cb := &callback{fn: fn}
	e.mu.Lock()
	if e.cbs == nil {
		e.cbs = map[string][]*callback{}
	}
	e.cbs[event] = append(e.cbs[event], cb)
	e.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			list := e.cbs[event]
			for i, x := range list {
				if x == cb {
					e.cbs[event] = append(list[:i], list[i+1:]...)
					return
				}
			}
		})
	}
}

func (e *emitters) fire(event string, params map[string]any) {
	e.mu.Lock()
	list := append([]*callback(nil), e.cbs[event]...)
	e.mu.Unlock()
	if params == nil {
		params = map[string]any{}
	}
	for _, cb := range list {
		cb.fn(params)
	}
}

var (
	embedOnce    sync.Once
	embedVersion string
	embedErr     error
)

func embeddedVersion() (string, error) {
	embedOnce.Do(func() {
		h := sha256.New()
		var pwVersion string
		err := fs.WalkDir(driverjs.FS, embedDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			data, err := driverjs.FS.ReadFile(path)
			if err != nil {
				return err
			}
			if path == embedDir+"/node_modules/patchright/package.json" {
				var meta struct {
					Version string `json:"version"`
				}
				if json.Unmarshal(data, &meta) == nil {
					pwVersion = meta.Version
				}
			}
			var header [16]byte
			binary.LittleEndian.PutUint64(header[:8], uint64(len(path)))
			binary.LittleEndian.PutUint64(header[8:], uint64(len(data)))
			h.Write(header[:])
			h.Write([]byte(path))
			h.Write(data)
			return nil
		})
		if err != nil {
			embedErr = fmt.Errorf("driver: scanning embedded tree: %w", err)
			return
		}
		sum := hex.EncodeToString(h.Sum(nil))[:12]
		embedVersion = sum
		if pwVersion != "" {
			embedVersion = pwVersion + "-" + sum
		}
	})
	return embedVersion, embedErr
}

func cacheBase() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("driver: cache directory: %w", err)
	}
	return filepath.Join(base, "odda"), nil
}

func cacheRoot() (string, error) {
	base, err := cacheBase()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "driver"), nil
}

func materialize() (string, error) {
	version, err := embeddedVersion()
	if err != nil {
		return "", err
	}
	root, err := cacheRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, version)
	if complete(dir) {
		return dir, nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("driver: cache directory: %w", err)
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return "", fmt.Errorf("driver: staging directory: %w", err)
	}
	if err := writeTree(staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := os.Rename(staging, dir); err != nil {
		_ = os.RemoveAll(staging)
		if complete(dir) {
			return dir, nil
		}
		return "", fmt.Errorf("driver: installing into cache: %w", err)
	}
	return dir, nil
}

func complete(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, shimName))
	return err == nil && info.Mode().IsRegular()
}

func writeTree(dst string) error {
	err := fs.WalkDir(driverjs.FS, embedDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(embedDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := driverjs.FS.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		return fmt.Errorf("driver: writing %s: %w", dst, err)
	}
	return nil
}
