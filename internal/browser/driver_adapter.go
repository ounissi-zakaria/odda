package browser

import (
	"context"
	"errors"
	"time"

	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/driver"
)

// See ADR-0063.
func NewManager(cfgHome string, cfg config.Config, drv *driver.Client, proxy ProxyLister, dataDir string) *Manager {
	return newManager(cfgHome, cfg, driverAdapter{drv}, proxy, dataDir)
}

// See ADR-0022.
func wrapDriverError(err error) error {
	if err == nil {
		return nil
	}
	var de *driver.Error
	if errors.As(err, &de) {
		return &driverError{Name: de.Name, Message: de.Message, err: err}
	}
	return err
}

type driverAdapter struct{ c *driver.Client }

func (d driverAdapter) LaunchPersistentContext(ctx context.Context, o LaunchOptions) (Context, error) {
	c, err := d.c.LaunchPersistentContext(ctx, o)
	if err != nil {
		return nil, wrapDriverError(err)
	}
	return contextAdapter{c}, nil
}

type contextAdapter struct{ c *driver.Context }

func (a contextAdapter) Close() error { return wrapDriverError(a.c.Close()) }

func (a contextAdapter) NewPage() (Page, error) {
	p, err := a.c.NewPage()
	if err != nil {
		return nil, wrapDriverError(err)
	}
	return pageAdapter{p}, nil
}

func (a contextAdapter) Pages() ([]Page, error) {
	ps, err := a.c.Pages()
	if err != nil {
		return nil, wrapDriverError(err)
	}
	pages := make([]Page, len(ps))
	for i, p := range ps {
		pages[i] = pageAdapter{p}
	}
	return pages, nil
}

func (a contextAdapter) OnPage(fn func(Page)) (off func()) {
	return a.c.OnPage(func(p *driver.Page) { fn(pageAdapter{p}) })
}

func (a contextAdapter) NewCDPSession(p Page) (CDPSession, error) {
	s, err := a.c.NewCDPSession(p.(pageAdapter).p)
	if err != nil {
		return nil, wrapDriverError(err)
	}
	return cdpAdapter{s}, nil
}

func (a contextAdapter) NewBrowserCDPSession() (CDPSession, error) {
	s, err := a.c.NewBrowserCDPSession()
	if err != nil {
		return nil, wrapDriverError(err)
	}
	return cdpAdapter{s}, nil
}

func (a contextAdapter) Cookies(urls ...string) ([]Cookie, error) {
	cs, err := a.c.Cookies(urls...)
	return cs, wrapDriverError(err)
}

func (a contextAdapter) ClearCookies(o ClearCookiesOptions) error {
	return wrapDriverError(a.c.ClearCookies(o))
}

func (a contextAdapter) AddCookies(cs []Cookie) error {
	return wrapDriverError(a.c.AddCookies(cs))
}

type pageAdapter struct{ p *driver.Page }

func (a pageAdapter) URL() (string, error) {
	url, err := a.p.URL()
	return url, wrapDriverError(err)
}

func (a pageAdapter) Title() (string, error) {
	title, err := a.p.Title()
	return title, wrapDriverError(err)
}

func (a pageAdapter) IsClosed() bool { return a.p.IsClosed() }

func (a pageAdapter) Close() error { return wrapDriverError(a.p.Close()) }

func (a pageAdapter) Goto(url string, timeout time.Duration, waitUntil string) error {
	_, err := a.p.Goto(url, timeout, waitUntil)
	return wrapDriverError(err)
}
func (a pageAdapter) EvaluateContext(ctx context.Context, expression string) (any, error) {
	v, err := a.p.EvaluateContext(ctx, expression)
	return v, wrapDriverError(err)
}

func (a pageAdapter) WaitForFunction(fn string, arg any, timeout time.Duration) (any, error) {
	v, err := a.p.WaitForFunction(fn, arg, timeout)
	return v, wrapDriverError(err)
}

func (a pageAdapter) Screenshot(otype string) ([]byte, error) {
	b, err := a.p.Screenshot(otype)
	return b, wrapDriverError(err)
}

func (a pageAdapter) AriaSnapshot(o AriaSnapshotOptions) (string, error) {
	s, err := a.p.AriaSnapshot(o)
	return s, wrapDriverError(err)
}

func (a pageAdapter) MouseClick(x, y float64) error { return wrapDriverError(a.p.MouseClick(x, y)) }

func (a pageAdapter) MouseMove(x, y float64) error { return wrapDriverError(a.p.MouseMove(x, y)) }

func (a pageAdapter) ElementByRef(ref string) Element {
	return elementAdapter{a.p.ElementByRef(ref)}
}

func (a pageAdapter) On(event string, fn func(params map[string]any)) (off func()) {
	return a.p.On(event, fn)
}

func (a pageAdapter) AcceptDialog(id string, promptText string) error {
	return wrapDriverError(a.p.AcceptDialog(id, promptText))
}

func (a pageAdapter) DismissDialog(id string) error { return wrapDriverError(a.p.DismissDialog(id)) }

func (a pageAdapter) SetFileChooserFiles(id string, files []string, timeout time.Duration) error {
	return wrapDriverError(a.p.SetFileChooserFiles(id, files, timeout))
}

func (a pageAdapter) CancelFileChooser(id string) error {
	return wrapDriverError(a.p.CancelFileChooser(id))
}

func (a pageAdapter) SettleFileChooser() error {
	return wrapDriverError(a.p.SettleFileChooser())
}

type elementAdapter struct{ e *driver.Element }

func (a elementAdapter) Click(timeout time.Duration) error {
	return wrapDriverError(a.e.Click(timeout))
}

func (a elementAdapter) Fill(value string, timeout time.Duration) error {
	return wrapDriverError(a.e.Fill(value, timeout))
}

func (a elementAdapter) Hover(timeout time.Duration) error {
	return wrapDriverError(a.e.Hover(timeout))
}

func (a elementAdapter) SetInputFiles(files []string, timeout time.Duration) error {
	return wrapDriverError(a.e.SetInputFiles(files, timeout))
}

type cdpAdapter struct{ s *driver.CDPSession }

func (a cdpAdapter) Send(method string, params map[string]any) (map[string]any, error) {
	r, err := a.s.Send(method, params)
	return r, wrapDriverError(err)
}

func (a cdpAdapter) On(event string, fn func(params map[string]any)) (off func()) {
	return a.s.On(event, fn)
}

func (a cdpAdapter) Detach() error { return wrapDriverError(a.s.Detach()) }
