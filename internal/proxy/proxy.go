// See ADR-0012, ADR-0013, ADR-0018, ADR-0050, ADR-0041, ADR-0061, ADR-0062, ADR-0063, ADR-0066.
package proxy

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/proxyscript"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

type Options struct {
	Capture     *flowstore.Capture
	Chain       Chain
	WS          *ws.Registry
	CARoot      string
	Log         *log.Logger
	Insecure    bool
	Upstream    string
	IgnoreHosts []string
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
	opts        Options
	log         *log.Logger
	ca          *authority
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	mu          sync.Mutex
	ambient     *listener
	listeners   map[string]*listener
	conns       map[*clientConn]struct{}
	up          *up.Upstream
	insecure    bool
	ignoreHosts []string
	netGen      uint64
	upstreamGen atomic.Uint64
	tlsGen      atomic.Uint64
	next        atomic.Int64
	closed      bool
}

func New(opts Options) (*Proxy, error) {
	if opts.Capture == nil {
		return nil, errors.New("proxy: Options.Capture is required")
	}
	up, err := parseUpstream(opts.Upstream)
	if err != nil {
		return nil, err
	}
	ignoreHosts, err := config.NormalizeIgnoreHosts(opts.IgnoreHosts)
	if err != nil {
		return nil, err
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
		opts:        opts,
		log:         logger,
		ca:          ca,
		ctx:         ctx,
		cancel:      cancel,
		listeners:   map[string]*listener{},
		conns:       map[*clientConn]struct{}{},
		up:          up,
		insecure:    opts.Insecure,
		ignoreHosts: ignoreHosts,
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

type netConfig struct {
	up       *up.Upstream
	insecure bool
	gen      uint64
}

func (p *Proxy) networkConfig() netConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return netConfig{up: p.up, insecure: p.insecure, gen: p.netGen}
}

func (p *Proxy) staleOrigin(o originConn) bool {
	g := o.gen()
	if g < p.upstreamGen.Load() {
		return true
	}
	return o.usesTLS() && g < p.tlsGen.Load()
}

func (p *Proxy) isInsecure() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.insecure
}

func (p *Proxy) shouldIgnore(host string) bool {
	p.mu.Lock()
	patterns := p.ignoreHosts
	p.mu.Unlock()
	return config.MatchIgnoreHost(patterns, host)
}

func (p *Proxy) SetIgnoreHosts(hosts []string) (bool, error) {
	next, err := config.NormalizeIgnoreHosts(hosts)
	if err != nil {
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false, errs.Browser("Proxy is closed")
	}
	if slices.Equal(p.ignoreHosts, next) {
		return false, nil
	}
	p.ignoreHosts = next
	return true, nil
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

func (p *Proxy) ApplyNetworkConfig(insecure bool, rawUpstream string) (int, bool, error) {
	up, err := parseUpstream(rawUpstream)
	if err != nil {
		return 0, false, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, false, errs.Browser("Proxy is closed")
	}
	prevRaw := ""
	if p.up != nil {
		prevRaw = p.up.Raw
	}
	upstreamChanged := prevRaw != rawUpstream
	insecureChanged := p.insecure != insecure
	if !upstreamChanged && !insecureChanged {
		p.mu.Unlock()
		return 0, false, nil
	}
	p.insecure = insecure
	p.up = up
	p.netGen++
	gen := p.netGen
	if upstreamChanged {
		p.upstreamGen.Store(gen)
	}
	if insecureChanged {
		p.tlsGen.Store(gen)
	}
	conns := make([]*clientConn, 0, len(p.conns))
	for cc := range p.conns {
		conns = append(conns, cc)
	}
	p.mu.Unlock()
	closed := 0
	for _, cc := range conns {
		closed += cc.retireStaleOrigins()
	}
	return closed, true, nil
}

func (p *Proxy) Upstream() string {
	nc := p.networkConfig()
	if nc.up == nil {
		return ""
	}
	return nc.up.Raw
}

func (p *Proxy) Insecure() bool { return p.isInsecure() }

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
