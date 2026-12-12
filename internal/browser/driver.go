package browser

import (
	"context"
	"time"

	"github.com/ounissi-zakaria/odda/internal/driver"
)

// See ADR-0040.
type (
	LaunchOptions       = driver.LaunchOptions
	AriaSnapshotOptions = driver.AriaSnapshotOptions
	ClearCookiesOptions = driver.ClearCookiesOptions
	Cookie              = driver.Cookie
)

const defaultNavigationTimeout = 30 * time.Second

type Element interface {
	Click(timeout time.Duration) error
	Fill(value string, timeout time.Duration) error
	Hover(timeout time.Duration) error
	SetInputFiles(files []string, timeout time.Duration) error
}

// See ADR-0022.
type CDPSession interface {
	Send(method string, params map[string]any) (map[string]any, error)
	On(event string, fn func(params map[string]any)) (off func())
	Detach() error
}

// See ADR-0022.
type Page interface {
	URL() (string, error)
	Title() (string, error)
	IsClosed() bool
	Close() error
	Goto(url string, timeout time.Duration, waitUntil string) error
	EvaluateContext(ctx context.Context, expression string) (any, error)
	WaitForFunction(fn string, arg any, timeout time.Duration) (any, error)
	Screenshot(otype string) ([]byte, error)
	AriaSnapshot(o AriaSnapshotOptions) (string, error)
	MouseClick(x, y float64) error
	MouseMove(x, y float64) error
	ElementByRef(ref string) Element
	On(event string, fn func(params map[string]any)) (off func())
	AcceptDialog(id string, promptText string) error
	DismissDialog(id string) error
	SetFileChooserFiles(id string, files []string, timeout time.Duration) error
	CancelFileChooser(id string) error
	SettleFileChooser() error
}

type Context interface {
	Close() error
	NewPage() (Page, error)
	Pages() ([]Page, error)
	OnPage(func(Page)) (off func())
	NewCDPSession(p Page) (CDPSession, error)
	NewBrowserCDPSession() (CDPSession, error)
	Cookies(urls ...string) ([]Cookie, error)
	ClearCookies(opts ClearCookiesOptions) error
	AddCookies([]Cookie) error
}

type Driver interface {
	LaunchPersistentContext(ctx context.Context, o LaunchOptions) (Context, error)
}
