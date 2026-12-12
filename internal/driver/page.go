package driver

import (
	"context"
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

type fileChooserFlag struct {
	FileChooser bool `json:"fileChooser"`
}

func (p *Page) callWithFileChooser(method string, params any) error {
	var r fileChooserFlag
	err := p.c.call(method, params, &r)
	if err == nil && r.FileChooser {
		p.disp.barrier()
	}
	return err
}

func (p *Page) EvaluateContext(ctx context.Context, expression string) (any, error) {
	var r struct {
		Value any `json:"value"`
	}
	err := p.c.callCtx(ctx, "pageEvaluate", struct {
		Page       int64  `json:"page"`
		Expression string `json:"expression"`
	}{p.id, expression}, &r, nil)
	return r.Value, err
}

// See ADR-0064.
func (p *Page) SettleFileChooser() error {
	return p.callWithFileChooser("pageSettleFileChooser", pageRef{p.id})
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

func (p *Page) MouseClick(x, y float64) error {
	return p.callWithFileChooser("pageMouseClick", point{p.id, x, y})
}

func (p *Page) MouseMove(x, y float64) error {
	return p.c.call("pageMouseMove", point{p.id, x, y}, nil)
}

type point struct {
	Page int64   `json:"page"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
}

func (p *Page) ElementByRef(ref string) *Element {
	return &Element{p: p, ref: ref}
}

// See ADR-0022, ADR-0064.
func (p *Page) AcceptDialog(id string, promptText string) error {
	return p.callWithFileChooser("dialogAccept", struct {
		Dialog     string `json:"dialog"`
		PromptText string `json:"promptText,omitempty"`
	}{id, promptText})
}

// See ADR-0022, ADR-0064.
func (p *Page) DismissDialog(id string) error {
	return p.callWithFileChooser("dialogDismiss", struct {
		Dialog string `json:"dialog"`
	}{id})
}

// See ADR-0064.
func (p *Page) SetFileChooserFiles(id string, files []string, timeout time.Duration) error {
	if files == nil {
		files = []string{}
	}
	return p.c.call("fileChooserSetFiles", struct {
		FileChooser string   `json:"fileChooser"`
		Files       []string `json:"files"`
		Timeout     float64  `json:"timeout"`
	}{id, files, millis(timeout)}, nil)
}

// See ADR-0064.
func (p *Page) CancelFileChooser(id string) error {
	return p.c.call("fileChooserCancel", struct {
		FileChooser string `json:"fileChooser"`
	}{id}, nil)
}

type Element struct {
	p   *Page
	ref string
}

type elementRef struct {
	Page int64  `json:"page"`
	Ref  string `json:"ref"`
}

func (e *Element) Click(timeout time.Duration) error {
	type body struct {
		elementRef
		Timeout float64 `json:"timeout"`
	}
	return e.p.callWithFileChooser("locatorClick", body{elementRef{e.p.id, e.ref}, millis(timeout)})
}

func (e *Element) Fill(value string, timeout time.Duration) error {
	type body struct {
		elementRef
		Value   string  `json:"value"`
		Timeout float64 `json:"timeout"`
	}
	return e.p.c.call("locatorFill", body{elementRef{e.p.id, e.ref}, value, millis(timeout)}, nil)
}

func (e *Element) Hover(timeout time.Duration) error {
	type body struct {
		elementRef
		Timeout float64 `json:"timeout"`
	}
	return e.p.c.call("locatorHover", body{elementRef{e.p.id, e.ref}, millis(timeout)}, nil)
}

func (e *Element) SetInputFiles(files []string, timeout time.Duration) error {
	type body struct {
		elementRef
		Files   []string `json:"files"`
		Timeout float64  `json:"timeout"`
	}
	if files == nil {
		files = []string{}
	}
	return e.p.c.call("locatorSetInputFiles", body{elementRef{e.p.id, e.ref}, files, millis(timeout)}, nil)
}
