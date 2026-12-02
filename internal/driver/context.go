package driver

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

type LaunchOptions struct {
	UserDataDir    string
	ExecutablePath string
	ProxyServer    string
	Args           []string
	Env            map[string]string
}

type contextRef struct {
	Context int64 `json:"context"`
}

type pageSummary struct {
	Page   int64 `json:"page"`
	Closed bool  `json:"closed"`
}

type pageCallback struct {
	fn func(*Page)
}

type Context struct {
	c      *Client
	id     int64
	closed atomic.Bool
	disp   dispatcher

	mu      sync.Mutex
	pageCbs []*pageCallback
}

func (c *Context) OnPage(fn func(*Page)) (off func()) {
	cb := &pageCallback{fn: fn}
	c.mu.Lock()
	c.pageCbs = append(c.pageCbs, cb)
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			for i, x := range c.pageCbs {
				if x == cb {
					c.pageCbs = append(c.pageCbs[:i], c.pageCbs[i+1:]...)
					return
				}
			}
		})
	}
}

func (c *Context) firePage(p *Page) {
	c.mu.Lock()
	list := append([]*pageCallback(nil), c.pageCbs...)
	c.mu.Unlock()
	for _, cb := range list {
		cb.fn(p)
	}
}

func (c *Context) Close() error {
	return c.c.call("contextClose", contextRef{c.id}, nil)
}

func (c *Context) NewPage() (*Page, error) {
	var r pageSummary
	err := c.c.call("contextNewPage", contextRef{c.id}, &r)
	if err != nil {
		return nil, err
	}
	return c.c.pageFor(r.Page, c, r.Closed), nil
}

func (c *Context) Pages() ([]*Page, error) {
	var r struct {
		Pages []pageSummary `json:"pages"`
	}
	err := c.c.call("contextPages", contextRef{c.id}, &r)
	if err != nil {
		return nil, err
	}
	pages := make([]*Page, 0, len(r.Pages))
	for _, ps := range r.Pages {
		pages = append(pages, c.c.pageFor(ps.Page, c, ps.Closed))
	}
	return pages, nil
}

func (c *Context) NewCDPSession(p *Page) (*CDPSession, error) {
	if p == nil {
		return nil, errors.New("driver: page is nil")
	}
	var r struct {
		Session int64 `json:"session"`
	}
	err := c.c.call("contextNewCDPSession", struct {
		Context int64 `json:"context"`
		Page    int64 `json:"page"`
	}{c.id, p.id}, &r)
	if err != nil {
		return nil, err
	}
	return c.c.sessionFor(r.Session, c.id, p.id), nil
}

func (c *Context) NewBrowserCDPSession() (*CDPSession, error) {
	var r struct {
		Session int64 `json:"session"`
	}
	err := c.c.call("browserNewCDPSession", contextRef{c.id}, &r)
	if err != nil {
		return nil, err
	}
	return c.c.sessionFor(r.Session, c.id, 0), nil
}

type Cookie struct {
	Name         string  `json:"name"`
	Value        string  `json:"value"`
	Domain       string  `json:"domain"`
	Path         string  `json:"path"`
	Expires      float64 `json:"expires"`
	HTTPOnly     bool    `json:"httpOnly"`
	Secure       bool    `json:"secure"`
	SameSite     string  `json:"sameSite"`
	PartitionKey string  `json:"partitionKey,omitempty"`
	URL          string  `json:"url,omitempty"`
}

type ClearCookiesOptions struct {
	Name   string
	Domain string
	Path   string
}

func (c *Context) Cookies(urls ...string) ([]Cookie, error) {
	var r struct {
		Cookies []Cookie `json:"cookies"`
	}
	err := c.c.call("contextCookies", struct {
		Context int64    `json:"context"`
		URLs    []string `json:"urls"`
	}{c.id, urls}, &r)
	return r.Cookies, err
}

func (c *Context) ClearCookies(opts ClearCookiesOptions) error {
	return c.c.call("contextClearCookies", struct {
		Context int64  `json:"context"`
		Name    string `json:"name,omitempty"`
		Domain  string `json:"domain,omitempty"`
		Path    string `json:"path,omitempty"`
	}{c.id, opts.Name, opts.Domain, opts.Path}, nil)
}

func (c *Context) AddCookies(cookies []Cookie) error {
	if cookies == nil {
		cookies = []Cookie{}
	}
	return c.c.call("contextAddCookies", struct {
		Context int64    `json:"context"`
		Cookies []Cookie `json:"cookies"`
	}{c.id, cookies}, nil)
}

func millis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
