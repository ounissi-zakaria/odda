package driver

import (
	"encoding/base64"
	"fmt"
	"sync/atomic"
	"time"
)

type Navigation struct {
	URL     string            `json:"url"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
}

type AriaSnapshotOptions struct {
	Mode  string
	Depth *int
	Boxes bool
}

type Page struct {
	emitters
	c      *Client
	ctx    *Context
	id     int64
	closed atomic.Bool
	disp   dispatcher
}

type pageRef struct {
	Page int64 `json:"page"`
}

func (p *Page) On(event string, fn func(params map[string]any)) (off func()) {
	off = p.emitters.on(event, fn)
	if event != "close" {
		_ = p.c.call("pageOn", struct {
			Page  int64  `json:"page"`
			Event string `json:"event"`
		}{p.id, event}, nil)
	}
	return off
}

func (p *Page) URL() (string, error) {
	var r struct {
		URL string `json:"url"`
	}
	err := p.c.call("pageURL", pageRef{p.id}, &r)
	return r.URL, err
}

func (p *Page) Title() (string, error) {
	var r struct {
		Title string `json:"title"`
	}
	err := p.c.call("pageTitle", pageRef{p.id}, &r)
	return r.Title, err
}

func (p *Page) IsClosed() bool { return p.closed.Load() }

func (p *Page) Close() error {
	return p.c.call("pageClose", pageRef{p.id}, nil)
}

func (p *Page) Goto(url string, timeout time.Duration, waitUntil string) (*Navigation, error) {
	var r struct {
		Navigation *Navigation `json:"navigation"`
	}
	err := p.c.call("pageGoto", struct {
		Page      int64   `json:"page"`
		URL       string  `json:"url"`
		Timeout   float64 `json:"timeout"`
		WaitUntil string  `json:"waitUntil,omitempty"`
	}{p.id, url, millis(timeout), waitUntil}, &r)
	return r.Navigation, err
}

func (p *Page) Evaluate(expression string) (any, error) {
	var r struct {
		Value any `json:"value"`
	}
	err := p.c.call("pageEvaluate", struct {
		Page       int64  `json:"page"`
		Expression string `json:"expression"`
	}{p.id, expression}, &r)
	return r.Value, err
}

func (p *Page) WaitForFunction(fn string, arg any, timeout time.Duration) (any, error) {
	var r struct {
		Value any `json:"value"`
	}
	err := p.c.call("pageWaitForFunction", struct {
		Page       int64   `json:"page"`
		Expression string  `json:"expression"`
		Arg        any     `json:"arg"`
		Timeout    float64 `json:"timeout"`
	}{p.id, fn, arg, millis(timeout)}, &r)
	return r.Value, err
}

func (p *Page) Screenshot(otype string) ([]byte, error) {
	var r struct {
		Data string `json:"data"`
	}
	err := p.c.call("pageScreenshot", struct {
		Page int64  `json:"page"`
		Type string `json:"type"`
	}{p.id, otype}, &r)
	if err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		return nil, fmt.Errorf("driver: screenshot: %w", err)
	}
	return data, nil
}

func (p *Page) AriaSnapshot(o AriaSnapshotOptions) (string, error) {
	var r struct {
		Snapshot string `json:"snapshot"`
	}
	err := p.c.call("pageAriaSnapshot", struct {
		Page  int64  `json:"page"`
		Mode  string `json:"mode,omitempty"`
		Depth *int   `json:"depth,omitempty"`
		Boxes bool   `json:"boxes,omitempty"`
	}{p.id, o.Mode, o.Depth, o.Boxes}, &r)
	return r.Snapshot, err
}

func (p *Page) DevicePixelRatio() (float64, error) {
	v, err := p.Evaluate("window.devicePixelRatio")
	if err != nil {
		return 0, err
	}
	f, ok := v.(float64)
	if !ok {
		return 0, fmt.Errorf("driver: devicePixelRatio evaluated to %T, not a number", v)
	}
	return f, nil
}

func (p *Page) MouseClick(x, y float64) error {
	return p.c.call("pageMouseClick", point{p.id, x, y}, nil)
}

func (p *Page) MouseMove(x, y float64) error {
	return p.c.call("pageMouseMove", point{p.id, x, y}, nil)
}

type point struct {
	Page int64   `json:"page"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
}

func (p *Page) LocatorByAriaRef(ref string) *Locator {
	return &Locator{p: p, ref: ref}
}

// See ADR-0022.
func (p *Page) AcceptDialog(id string, promptText string) error {
	return p.c.call("dialogAccept", struct {
		Dialog     string `json:"dialog"`
		PromptText string `json:"promptText,omitempty"`
	}{id, promptText}, nil)
}

// See ADR-0022.
func (p *Page) DismissDialog(id string) error {
	return p.c.call("dialogDismiss", struct {
		Dialog string `json:"dialog"`
	}{id}, nil)
}

type Locator struct {
	p   *Page
	ref string
}

type locatorRef struct {
	Page int64  `json:"page"`
	Ref  string `json:"ref"`
}

func (l *Locator) Click(timeout time.Duration) error {
	type body struct {
		locatorRef
		Timeout float64 `json:"timeout"`
	}
	return l.p.c.call("locatorClick", body{locatorRef{l.p.id, l.ref}, millis(timeout)}, nil)
}

func (l *Locator) Fill(value string, timeout time.Duration) error {
	type body struct {
		locatorRef
		Value   string  `json:"value"`
		Timeout float64 `json:"timeout"`
	}
	return l.p.c.call("locatorFill", body{locatorRef{l.p.id, l.ref}, value, millis(timeout)}, nil)
}

func (l *Locator) Hover(timeout time.Duration) error {
	type body struct {
		locatorRef
		Timeout float64 `json:"timeout"`
	}
	return l.p.c.call("locatorHover", body{locatorRef{l.p.id, l.ref}, millis(timeout)}, nil)
}

func (l *Locator) SetInputFiles(files []string, timeout time.Duration) error {
	type body struct {
		locatorRef
		Files   []string `json:"files"`
		Timeout float64  `json:"timeout"`
	}
	if files == nil {
		files = []string{}
	}
	return l.p.c.call("locatorSetInputFiles", body{locatorRef{l.p.id, l.ref}, files, millis(timeout)}, nil)
}
