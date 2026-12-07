// See ADR-0012, ADR-0013, ADR-0018, ADR-0024, ADR-0050, ADR-0041, ADR-0061.
package proxy

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/proxyscript"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

const flipNote = "open connections were closed so the new path applies immediately; in-flight requests on them are aborted"

type Options struct {
	Capture *flowstore.Capture
	Chain   Chain
	WS      *ws.Registry
	CARoot  string
	Log     *log.Logger
}

type Chain interface {
	Request(*exchange.Exchange) error
	Response(*exchange.Exchange) error
	WSMessage(*exchange.Exchange, exchange.WSMessage) error
}

type listener struct {
	net       net.Listener
	browserID *string
	url       string
}

type Proxy struct {
	opts      Options
	log       *log.Logger
	ca        *authority
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	mu        sync.Mutex
	ambient   *listener
	listeners map[string]*listener
	conns     map[*clientConn]struct{}
	up        *upstream
	next      atomic.Int64
	closed    bool
}

func New(opts Options) (*Proxy, error) {
	if opts.Capture == nil {
		return nil, errors.New("proxy: Options.Capture is required")
	}
	caRoot := opts.CARoot
	if caRoot == "" {
		var err error
		if caRoot, err = os.MkdirTemp("", "odda-ca-"); err != nil {
			return nil, err
		}
	}
	ca, err := loadAuthority(caRoot)
	if err != nil {
		return nil, err
	}
	logger := opts.Log
	if logger == nil {
		logger = log.New(os.Stderr, "odda proxy: ", log.LstdFlags)
	}
	if m, ok := opts.Chain.(*proxyscript.Manager); ok {
		m.SetLogger(logger)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Proxy{
		opts:      opts,
		log:       logger,
		ca:        ca,
		ctx:       ctx,
		cancel:    cancel,
		listeners: map[string]*listener{},
		conns:     map[*clientConn]struct{}{},
	}
	ambient, err := p.listen(nil)
	if err != nil {
		cancel()
		return nil, err
	}
	p.ambient = ambient
	return p, nil
}

func (p *Proxy) listen(browserID *string) (*listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l := &listener{net: ln, browserID: browserID, url: "http://" + ln.Addr().String()}
	p.mu.Lock()
	p.listeners[l.url] = l
	p.mu.Unlock()
	p.wg.Add(1)
	go p.acceptLoop(l)
	return l, nil
}

func (p *Proxy) acceptLoop(l *listener) {
	defer p.wg.Done()
	for {
		c, err := l.net.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		cc := p.track(c, l)
		go cc.serve()
	}
}

func (p *Proxy) logf(format string, args ...any) { p.log.Printf(format, args...) }

func (p *Proxy) upstream() *upstream {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.up
}

func (p *Proxy) recordConnectError(req *httpx.Request, browserID *string, msg string) {
	if _, err := p.opts.Capture.ConnectError(req, browserID, msg); err != nil {
		p.logf("capture connect error failed: %v", err)
	}
}

func (p *Proxy) URL() string { return p.ambient.url }

func (p *Proxy) Listen(browserID string) (string, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return "", errs.Browser("Proxy is closed")
	}
	for _, l := range p.listeners {
		if l.browserID != nil && *l.browserID == browserID {
			url := l.url
			p.mu.Unlock()
			return url, nil
		}
	}
	p.mu.Unlock()
	id := browserID
	l, err := p.listen(&id)
	if err != nil {
		return "", errs.Browser("Cannot listen for browser %s: %v", browserID, err)
	}
	return l.url, nil
}

func (p *Proxy) Unlisten(url string) error {
	p.mu.Lock()
	l := p.listeners[url]
	if l != nil {
		delete(p.listeners, url)
	}
	p.mu.Unlock()
	if l == nil {
		return errs.Browser("Proxy listener %s not found", url)
	}
	p.closeListener(l)
	return nil
}

func (p *Proxy) closeListener(l *listener) {
	l.net.Close()
	p.mu.Lock()
	var conns []*clientConn
	for cc := range p.conns {
		if cc.listener == l {
			conns = append(conns, cc)
		}
	}
	p.mu.Unlock()
	for _, cc := range conns {
		cc.close()
	}
}

func (p *Proxy) SetUpstream(rawURL, auth string) error {
	_, err := p.SetUpstreamResult(rawURL, auth)
	return err
}

func (p *Proxy) ClearUpstream() error {
	_, err := p.ClearUpstreamResult()
	return err
}

func (p *Proxy) SetUpstreamResult(rawURL, auth string) (map[string]any, error) {
	up, err := parseUpstream(rawURL, auth)
	if err != nil {
		return nil, err
	}
	return p.flip(up, rawURL), nil
}

func (p *Proxy) ClearUpstreamResult() (map[string]any, error) {
	if p.isClosed() {
		return nil, errs.Browser("Proxy is closed")
	}
	return p.flip(nil, ""), nil
}

func (p *Proxy) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *Proxy) flip(up *upstream, rawURL string) map[string]any {
	p.mu.Lock()
	p.up = up
	conns := make([]*clientConn, 0, len(p.conns))
	for cc := range p.conns {
		conns = append(conns, cc)
	}
	p.mu.Unlock()
	closed := 0
	for _, cc := range conns {
		if cc.close() {
			closed++
		}
	}
	result := p.UpstreamState()
	result["note"] = flipNote
	result["closed_connections"] = closed
	return result
}

func (p *Proxy) Upstream() (url, auth string, ok bool) {
	up := p.upstream()
	if up == nil {
		return "", "", false
	}
	return up.raw, up.auth, true
}

func (p *Proxy) UpstreamState() map[string]any {
	up := p.upstream()
	state := map[string]any{"upstream": nil, "auth_set": false}
	if up != nil {
		state["upstream"] = up.raw
		state["auth_set"] = up.authHeader != ""
	}
	return state
}

func (p *Proxy) InstallScript(dataDir, name, source string) (map[string]any, error) {
	m, ok := p.opts.Chain.(*proxyscript.Manager)
	if !ok {
		return nil, errs.Browser("No proxy-script manager is attached to the proxy")
	}
	return m.Install(dataDir, name, source, true)
}

func (p *Proxy) ListScripts(dataDir string) []map[string]any {
	m, ok := p.opts.Chain.(*proxyscript.Manager)
	if !ok {
		return []map[string]any{}
	}
	return m.List(dataDir)
}

func (p *Proxy) RemoveScript(dataDir, name string) (map[string]any, error) {
	m, ok := p.opts.Chain.(*proxyscript.Manager)
	if !ok {
		return nil, errs.Browser("No proxy-script manager is attached to the proxy")
	}
	return m.Remove(dataDir, name)
}

func (p *Proxy) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	listeners := make([]*listener, 0, len(p.listeners))
	for _, l := range p.listeners {
		listeners = append(listeners, l)
	}
	p.listeners = map[string]*listener{}
	p.mu.Unlock()
	for _, l := range listeners {
		p.closeListener(l)
	}
	p.cancel()
	p.wg.Wait()
	return nil
}
