package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/browser"
	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/fas"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"github.com/ounissi-zakaria/odda/internal/request"
	"github.com/ounissi-zakaria/odda/internal/rules"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

// See ADR-0019, ADR-0020, ADR-0027, ADR-0061.

const (
	multiNameMinNames = 2
	repeatMin         = 2
)

var NavigateWaitUntil = []string{"load", "domcontentloaded", "networkidle", "commit"}

var navigateSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"browser_id": map[string]any{"type": "string"},
		"tab_id":     map[string]any{"type": "integer"},
		"url":        map[string]any{"type": "string"},
		"timeout": map[string]any{
			"anyOf":   []any{map[string]any{"type": "number"}, map[string]any{"type": "null"}},
			"default": 30.0,
		},
		"wait_until": map[string]any{
			"anyOf":   []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}},
			"default": "load",
		},
	},
	"required":             []any{"browser_id", "tab_id", "url"},
	"additionalProperties": false,
}

var configSetSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"max_browsers":          map[string]any{"type": "integer"},
		"stale_browser_timeout": map[string]any{"type": "integer"},
		"vnc_bind":              map[string]any{"type": "string"},
		"insecure":              map[string]any{"type": "boolean"},
		"upstream":              map[string]any{"type": []any{"string", "null"}},
		"ignore_hosts": map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "string"},
		},
	},
	"additionalProperties": false,
}

type optString struct {
	set bool
	val string
}

func (o *optString) UnmarshalJSON(data []byte) error {
	o.set = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		o.val = ""
		return nil
	}
	return json.Unmarshal(data, &o.val)
}

type configSetIn struct {
	MaxBrowsers         *int      `json:"max_browsers,omitempty"`
	StaleBrowserTimeout *int      `json:"stale_browser_timeout,omitempty"`
	VNCBind             *string   `json:"vnc_bind,omitempty"`
	Insecure            *bool     `json:"insecure,omitempty"`
	Upstream            optString `json:"upstream,omitempty"`
	IgnoreHosts         *[]string `json:"ignore_hosts,omitempty"`
}

type browserIDIn struct {
	BrowserID string `json:"browser_id"`
}

type tabIn struct {
	BrowserID string `json:"browser_id"`
	TabID     int    `json:"tab_id"`
}

type screenshotIn struct {
	BrowserID   string  `json:"browser_id"`
	TabID       int     `json:"tab_id"`
	Output      *string `json:"output,omitempty"`
	Annotate    *bool   `json:"annotate,omitempty"`
	ReturnImage *bool   `json:"return_image,omitempty"`
}

func add[In any](s *mcp.Server, name, desc string, h func(in In) (any, error)) {
	addCtx(s, &mcp.Tool{Name: name, Description: desc}, func(_ context.Context, in In) (any, error) { return h(in) })
}

func addCtx[In any](s *mcp.Server, tool *mcp.Tool, h func(ctx context.Context, in In) (any, error)) {
	described[In](tool)
	mcp.AddTool(s, tool, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		v, err := h(ctx, in)
		if err != nil {
			var te toolError
			if !errs.IsAnticipated(err) && !errors.As(err, &te) {
				slog.Error("unexpected tool error", "tool", tool.Name, "err", err)
			}
			return nil, nil, err
		}
		return shapeResult(v), nil, nil
	})
}

func signature[In any]() string {
	t := reflect.TypeFor[In]()
	var parts []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		if strings.Contains(opts, "omitempty") {
			parts = append(parts, "`"+name+"`")
		} else {
			parts = append(parts, "`"+name+"`*")
		}
	}
	if len(parts) == 0 {
		return "Takes nothing."
	}
	return "Takes " + strings.Join(parts, ", ") + " (`*` = required)."
}

func described[In any](tool *mcp.Tool) *mcp.Tool {
	tool.Description = signature[In]() + " " + tool.Description
	return tool
}

func registerTools(s *mcp.Server, st *State) {
	b := st.Browsers
	p := st.Proxy
	r := st.Rules

	add(s, "browser_open", "Open a browser: no browser_id creates a fresh one; a supplied id reopens that closed record (same id, same profile).", func(in struct {
		BrowserID *string `json:"browser_id,omitempty"`
	}) (any, error) {
		return b.OpenBrowser(in.BrowserID)
	})
	add(s, "browser_close", "Close a browser instance by id.", func(in browserIDIn) (any, error) { return b.CloseBrowser(in.BrowserID) })
	add(s, "browser_list", "List every browser record in the data dir, alphabetically.", func(in struct{}) (any, error) { return b.ListBrowsers(), nil })
	add(s, "tabs_list", "List open tabs, optionally filtered to one browser. A tab whose title has not loaded within 2 s is listed with an empty title.", func(in struct {
		BrowserID *string `json:"browser_id,omitempty"`
	}) (any, error) {
		return b.ListTabs(in.BrowserID)
	})
	add(s, "tabs_open", "Open a new tab in a browser, optionally navigating to a URL.", func(in struct {
		BrowserID string  `json:"browser_id"`
		URL       *string `json:"url,omitempty"`
	}) (any, error) {
		return b.OpenTab(in.BrowserID, in.URL)
	})
	add(s, "tabs_close", "Close a tab in a browser.", func(in tabIn) (any, error) { return b.CloseTab(in.BrowserID, in.TabID) })
	add(s, "dialog_handle", "Accept or dismiss the tab's open alert/confirm/prompt dialog.", func(in struct {
		BrowserID  string  `json:"browser_id"`
		TabID      int     `json:"tab_id"`
		Action     string  `json:"action"`
		PromptText *string `json:"prompt_text,omitempty"`
	}) (any, error) {
		return b.HandleDialog(in.BrowserID, in.TabID, in.Action, in.PromptText)
	})
	addCtx(s, &mcp.Tool{Name: "navigate", Description: "Navigate an existing tab to a URL.", InputSchema: navigateSchema}, func(_ context.Context, in struct {
		BrowserID string   `json:"browser_id"`
		TabID     int      `json:"tab_id"`
		URL       string   `json:"url"`
		Timeout   *float64 `json:"timeout,omitempty"`
		WaitUntil *string  `json:"wait_until,omitempty"`
	}) (any, error) {
		waitUntil := "load"
		if in.WaitUntil != nil {
			waitUntil = *in.WaitUntil
		}
		if !contains(NavigateWaitUntil, waitUntil) {
			return nil, errs.Param("wait_until must be one of %s, got %s", strings.Join(NavigateWaitUntil, ", "), pyjson.Repr(waitUntil))
		}
		timeout := 30.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		return b.Navigate(in.BrowserID, in.TabID, in.URL, time.Duration(timeout*float64(time.Second)), waitUntil)
	})
	add(s, "eval", "Execute JavaScript in the target tab and return the raw value.\n\njs is an expression; a statement list also runs, and `await` is\nallowed (a statement list that awaits must `return` its value). Returned\nPromises are awaited; the value must be JSON-serializable. timeout is\nthe wait budget in seconds (default 30, 0 = no limit).\n", func(in struct {
		BrowserID string   `json:"browser_id"`
		TabID     int      `json:"tab_id"`
		JS        *string  `json:"js,omitempty"`
		File      *string  `json:"file,omitempty"`
		Timeout   *float64 `json:"timeout,omitempty"`
	}) (any, error) {
		if in.JS != nil && in.File != nil {
			return nil, errs.Param("Provide either js or file, not both")
		}
		if in.JS == nil && in.File == nil {
			return nil, errs.Param("Provide js <code> or file <path>")
		}
		js := in.JS
		if in.File != nil {
			text, err := readPayloadFile(*in.File)
			if err != nil {
				return nil, err
			}
			js = &text
		}
		timeout := 30.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		return b.Eval(in.BrowserID, in.TabID, *js, time.Duration(timeout*float64(time.Second)))
	})
	add(s, "wait_for", "Poll a JS expression until it's truthy or timeout in the target tab.", func(in struct {
		BrowserID  string   `json:"browser_id"`
		TabID      int      `json:"tab_id"`
		Expression string   `json:"expression"`
		Timeout    *float64 `json:"timeout,omitempty"`
	}) (any, error) {
		timeout := 30.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		return b.WaitFor(in.BrowserID, in.TabID, in.Expression, time.Duration(timeout*float64(time.Second)))
	})
	mcp.AddTool(s, described[screenshotIn](&mcp.Tool{Name: "screenshot", Description: "Capture a JPEG of the target tab's viewport. With `annotate`, every snapshot ref is boxed and numbered on the image and a legend maps each number to its ref — easier to take in at a glance than `page_snapshot` when seeing the page is enough."}), func(_ context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
		annotate := in.Annotate != nil && *in.Annotate
		returnImage := true
		if in.ReturnImage != nil {
			returnImage = *in.ReturnImage
		}
		path, legend, err := b.Screenshot(in.BrowserID, in.TabID, in.Output, annotate)
		if err != nil {
			return nil, nil, err
		}
		blocks := []mcp.Content{&mcp.TextContent{Text: path}}
		if legend != "" {
			blocks = append(blocks, &mcp.TextContent{Text: legend})
		}
		if returnImage {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, nil, err
			}
			blocks = append(blocks, &mcp.ImageContent{Data: data, MIMEType: "image/jpeg"})
		}
		return &mcp.CallToolResult{Content: blocks}, nil, nil
	})
	add(s, "page_snapshot", "Take an agent-readable snapshot of the page's accessibility tree.", func(in struct {
		BrowserID string `json:"browser_id"`
		TabID     int    `json:"tab_id"`
		Depth     *int   `json:"depth,omitempty"`
		Boxes     *bool  `json:"boxes,omitempty"`
		Diff      *bool  `json:"diff,omitempty"`
	}) (any, error) {
		boxes := in.Boxes != nil && *in.Boxes
		diff := in.Diff != nil && *in.Diff
		return b.PageSnapshot(in.BrowserID, in.TabID, in.Depth, boxes, diff)
	})
	add(s, "page_find", "Search the page's accessibility snapshot for a regex.", func(in struct {
		BrowserID string `json:"browser_id"`
		TabID     int    `json:"tab_id"`
		Regex     string `json:"regex"`
		Boxes     *bool  `json:"boxes,omitempty"`
	}) (any, error) {
		boxes := in.Boxes != nil && *in.Boxes
		return b.PageFind(in.BrowserID, in.TabID, in.Regex, boxes)
	})
	add(s, "page_click", "Click the element identified by ref, or at viewport coordinates.", func(in struct {
		BrowserID string   `json:"browser_id"`
		TabID     int      `json:"tab_id"`
		Ref       *string  `json:"ref,omitempty"`
		X         *float64 `json:"x,omitempty"`
		Y         *float64 `json:"y,omitempty"`
		Timeout   *float64 `json:"timeout,omitempty"`
	}) (any, error) {
		timeout := 5.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		return targetAction(in.Ref, in.X, in.Y, func(x, y float64) (map[string]any, error) { return b.PageClickCoords(in.BrowserID, in.TabID, x, y) }, func(ref string) (map[string]any, error) {
			return b.PageClick(in.BrowserID, in.TabID, ref, time.Duration(timeout*float64(time.Second)))
		})
	})
	add(s, "page_fill", "Fill the element identified by ref with value.", func(in struct {
		BrowserID string   `json:"browser_id"`
		TabID     int      `json:"tab_id"`
		Ref       string   `json:"ref"`
		Value     *string  `json:"value,omitempty"`
		File      *string  `json:"file,omitempty"`
		Timeout   *float64 `json:"timeout,omitempty"`
	}) (any, error) {
		if in.Value != nil && in.File != nil {
			return nil, errs.Param("Provide either value or file, not both")
		}
		if in.Value == nil && in.File == nil {
			return nil, errs.Param("Provide value <string> or file <path>")
		}
		value := in.Value
		if in.File != nil {
			text, err := readPayloadFile(*in.File)
			if err != nil {
				return nil, err
			}
			value = &text
		}
		timeout := 5.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		return b.PageFill(in.BrowserID, in.TabID, in.Ref, *value, time.Duration(timeout*float64(time.Second)))
	})
	add(s, "page_hover", "Hover the element identified by ref, or at viewport coordinates.", func(in struct {
		BrowserID string   `json:"browser_id"`
		TabID     int      `json:"tab_id"`
		Ref       *string  `json:"ref,omitempty"`
		X         *float64 `json:"x,omitempty"`
		Y         *float64 `json:"y,omitempty"`
		Timeout   *float64 `json:"timeout,omitempty"`
	}) (any, error) {
		timeout := 5.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		return targetAction(in.Ref, in.X, in.Y, func(x, y float64) (map[string]any, error) { return b.PageHoverCoords(in.BrowserID, in.TabID, x, y) }, func(ref string) (map[string]any, error) {
			return b.PageHover(in.BrowserID, in.TabID, ref, time.Duration(timeout*float64(time.Second)))
		})
	})
	add(s, "page_upload", "Upload local files to a file input (with ref) or to the tab's pending file chooser (without ref); an empty files list without ref cancels a pending chooser.", func(in struct {
		BrowserID string   `json:"browser_id"`
		TabID     int      `json:"tab_id"`
		Ref       *string  `json:"ref,omitempty"`
		Files     []string `json:"files"`
		Timeout   *float64 `json:"timeout,omitempty"`
	}) (any, error) {
		timeout := 5.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		ref := ""
		if in.Ref != nil {
			ref = *in.Ref
		}
		return b.PageUpload(in.BrowserID, in.TabID, ref, in.Files, time.Duration(timeout*float64(time.Second)))
	})
	add(s, "event_listeners", "List JavaScript event listeners on window and document in the target tab.", func(in tabIn) (any, error) { return b.EventListeners(in.BrowserID, in.TabID) })
	add(s, "cookies_list", "Return a browser's cookie jar as one JSON array.", func(in struct {
		BrowserID string  `json:"browser_id"`
		URL       *string `json:"url,omitempty"`
	}) (any, error) {
		url := ""
		if in.URL != nil {
			url = *in.URL
		}
		return b.CookiesList(in.BrowserID, url)
	})
	add(s, "cookies_clear", "Delete cookies from a browser's jar.", func(in struct {
		BrowserID string  `json:"browser_id"`
		Name      *string `json:"name,omitempty"`
		Domain    *string `json:"domain,omitempty"`
		Path      *string `json:"path,omitempty"`
	}) (any, error) {
		return b.CookiesClear(in.BrowserID, in.Name, in.Domain, in.Path)
	})
	add(s, "cookies_set", "Plant cookies into a browser's jar.", func(in struct {
		BrowserID string           `json:"browser_id"`
		Cookies   []map[string]any `json:"cookies"`
	}) (any, error) {
		for i, cookie := range in.Cookies {
			name, _ := cookie["name"].(string)
			_, hasValue := cookie["value"]
			_, hasURL := cookie["url"]
			_, hasDomain := cookie["domain"]
			_, hasPath := cookie["path"]
			switch {
			case name == "" || !hasValue:
				return nil, errs.Param("cookies[%d] needs name and value", i)
			case !hasURL && (!hasDomain || !hasPath):
				return nil, errs.Param("cookies[%d] needs url or domain and path", i)
			case hasURL && hasDomain:
				return nil, errs.Param("cookies[%d] takes url or domain and path, not both", i)
			}
		}
		return b.CookiesSet(in.BrowserID, in.Cookies)
	})
	add(s, "request_clone", "Clone a captured flow's request into an editable request.", func(in struct {
		FlowID string `json:"flow_id"`
		Name   string `json:"name"`
		Force  *bool  `json:"force,omitempty"`
	}) (any, error) {
		return request.Clone(st.Writer, in.FlowID, in.Name, flag(in.Force))
	})
	add(s, "request_new", "Create a new empty editable request.\n\nWrites .odda/requests/<name>/request plus a meta.json sidecar.\nHTTP/1.1 request files are wire-faithful: their bytes go on the\nsocket verbatim. HTTP/2 request files are frame-sources: parsed\ninto header values and translated to H2 frames, so the line\nterminator (line_terminator, default CRLF) decides how the file\nsplits into header values; a Host header translates to\n:authority.\n", func(in struct {
		Name           string  `json:"name"`
		Host           string  `json:"host"`
		Protocol       *string `json:"protocol,omitempty"`
		Port           *int    `json:"port,omitempty"`
		LineTerminator *[]int  `json:"line_terminator,omitempty"`
		Force          *bool   `json:"force,omitempty"`
	}) (any, error) {
		protocol := "https"
		if in.Protocol != nil {
			protocol = *in.Protocol
		}
		lt := []byte("\r\n")
		if in.LineTerminator != nil {
			lt = make([]byte, len(*in.LineTerminator))
			for i, v := range *in.LineTerminator {
				lt[i] = byte(v)
			}
		}
		return request.New(st.Writer, in.Name, in.Host, protocol, in.Port, lt, flag(in.Force))
	})
	add(s, "request_send", "Send editable request(s) and record each response as a flow.\n\nArity selects the mode: one name → one flow (an HTTP/1.1 101\nWebSocket upgrade stays open as a live WebSocket under that\nflow id); names (two or more) → one connection, in order\n(HTTP/1.1 sequential keep-alive, or pipelining for\nsend-all-then-read-all; HTTP/2 concurrent streams); repeat >= 2\nwith one name → N concurrent copies. Errors are recorded as\nerror flows, not tool errors. Requests bypass odda's capture\nproxy, dialing direct or tunneling through the configured\nsession upstream when set.\n", func(in struct {
		Name             *string   `json:"name,omitempty"`
		Names            *[]string `json:"names,omitempty"`
		Repeat           *int      `json:"repeat,omitempty"`
		Timeout          *float64  `json:"timeout,omitempty"`
		FixContentLength *bool     `json:"fix_content_length,omitempty"`
		Insecure         *bool     `json:"insecure,omitempty"`
		Pipelining       *bool     `json:"pipelining,omitempty"`
	}) (any, error) {
		timeout := 30.0
		if in.Timeout != nil {
			timeout = *in.Timeout
		}
		cfg := st.GetConfig()
		opts := request.SendOptions{FixContentLength: flag(in.FixContentLength), Timeout: timeout, Insecure: flagOr(in.Insecure, cfg.Insecure), Upstream: cfg.Upstream, WS: st.WS}
		if in.Repeat != nil && in.Names != nil {
			return nil, toolError("repeat is single-name only; use repeat with one name, or names (multi-name) without repeat (the combo is ambiguous)")
		}
		if in.Repeat != nil && flag(in.Pipelining) {
			return nil, toolError("repeat is concurrent; pipelining is H1 multi-name sequential — they cannot be combined")
		}
		if in.Names != nil && len(*in.Names) >= multiNameMinNames {
			return request.SendMultiName(st.Writer, *in.Names, opts, flag(in.Pipelining))
		}
		if in.Repeat != nil && *in.Repeat >= repeatMin {
			return request.SendRepeat(st.Writer, *in.Name, *in.Repeat, opts)
		}
		if in.Name == nil {
			return nil, toolError("Provide name (single or repeat) or names (multi-name)")
		}
		rec, err := request.Send(st.Writer, *in.Name, opts)
		return map[string]any{"result": rec}, err
	})
	add(s, "ws_list", "List WebSockets currently open in this session (proxied and direct).", func(struct{}) (any, error) {
		return st.WS.List(), nil
	})
	addCtx(s, &mcp.Tool{Name: "ws_send", Description: "Send one client-to-server WebSocket message on an open flow_id without waiting for replies.\n\nopcode defaults to 'text' (UTF-8); for 'binary', inline content is latin-1-escaped (matching ws.jsonl) and file sends raw bytes.\n"}, func(ctx context.Context, in struct {
		FlowID  string  `json:"flow_id"`
		Content *string `json:"content,omitempty"`
		File    *string `json:"file,omitempty"`
		Opcode  *string `json:"opcode,omitempty"`
	}) (any, error) {
		opcode := "text"
		if in.Opcode != nil {
			opcode = *in.Opcode
		}
		payload, err := ws.DecodePayload(opcode, in.Content, in.File)
		if err != nil {
			return nil, err
		}
		return st.WS.Send(ctx, in.FlowID, opcode, payload)
	})
	addCtx(s, &mcp.Tool{Name: "ws_close", Description: "Close an open WebSocket by flow_id (default code 1000, empty reason) and seal its ws.jsonl sidecar."}, func(ctx context.Context, in struct {
		FlowID string  `json:"flow_id"`
		Code   *int    `json:"code,omitempty"`
		Reason *string `json:"reason,omitempty"`
	}) (any, error) {
		code := 1000
		if in.Code != nil {
			code = *in.Code
		}
		return st.WS.CloseSocket(ctx, in.FlowID, code, str(in.Reason))
	})
	add(s, "proxy_url", "Return the HTTP proxy URL. The proxy's CA certificate (PEM) is at `"+p.CACertPath()+"`.", func(struct{}) (any, error) { return p.URL(), nil })
	add(s, "config_get", "Return the effective session configuration (upstream credentials redacted).", func(struct{}) (any, error) { return st.GetConfig().Map(), nil })
	addCtx(s, &mcp.Tool{
		Name:        "config_set",
		Description: "Override session configuration for this MCP session only (never writes config.toml).\n\nSetting upstream to \"\" or null restores direct egress. Setting ignore_hosts replaces the list of exact hosts or leading-wildcard subdomain patterns (*.example.com, subdomains only) passed through the proxy without MITM or capture ([] clears it). Changing insecure or upstream retires affected pooled origin connections so subsequent requests use the new setting immediately while in-flight requests and active tunnels finish; changing ignore_hosts applies to new connections and subsequent plain-HTTP requests. Loopback targets are unreachable via a remote upstream. Do not change max_browsers, stale_browser_timeout, or vnc_bind without explicit user permission.\n",
		InputSchema: configSetSchema,
	}, func(_ context.Context, in configSetIn) (any, error) {
		patch := config.Overrides{}
		if in.MaxBrowsers != nil {
			patch["max_browsers"] = *in.MaxBrowsers
		}
		if in.StaleBrowserTimeout != nil {
			patch["stale_browser_timeout"] = *in.StaleBrowserTimeout
		}
		if in.VNCBind != nil {
			patch["vnc_bind"] = *in.VNCBind
		}
		if in.Insecure != nil {
			patch["insecure"] = *in.Insecure
		}
		if in.Upstream.set {
			patch["upstream"] = in.Upstream.val
		}
		if in.IgnoreHosts != nil {
			patch["ignore_hosts"] = *in.IgnoreHosts
		}
		return st.SetConfig(patch)
	})

	add(s, "coverage_start", "Enable block-level coverage on the target tab.", func(in tabIn) (any, error) { return b.CoverageStart(in.BrowserID, in.TabID) })
	add(s, "coverage_snapshot", "Read cumulative per-block hit counts on the target tab without stopping; browser-internal and extension scripts are excluded by default.", func(in struct {
		BrowserID       string  `json:"browser_id"`
		TabID           int     `json:"tab_id"`
		URLFilter       *string `json:"url_filter,omitempty"`
		OnlyExecuted    *bool   `json:"only_executed,omitempty"`
		IncludeInternal *bool   `json:"include_internal,omitempty"`
		Summary         *bool   `json:"summary,omitempty"`
		WithLines       *bool   `json:"with_lines,omitempty"`
		Delta           *bool   `json:"delta,omitempty"`
	}) (any, error) {
		return b.CoverageSnapshot(in.BrowserID, in.TabID, dynamic.CoverageOptions{
			URLFilter:       str(in.URLFilter),
			OnlyExecuted:    flag(in.OnlyExecuted),
			IncludeInternal: flag(in.IncludeInternal),
			Summary:         flag(in.Summary),
			WithLines:       flag(in.WithLines),
			Delta:           flag(in.Delta),
		})
	})
	add(s, "coverage_stop", "Take a final cumulative coverage snapshot and stop recording; browser-internal and extension scripts are excluded by default.", func(in struct {
		BrowserID       string  `json:"browser_id"`
		TabID           int     `json:"tab_id"`
		URLFilter       *string `json:"url_filter,omitempty"`
		OnlyExecuted    *bool   `json:"only_executed,omitempty"`
		IncludeInternal *bool   `json:"include_internal,omitempty"`
		Summary         *bool   `json:"summary,omitempty"`
		WithLines       *bool   `json:"with_lines,omitempty"`
	}) (any, error) {
		return b.CoverageStop(in.BrowserID, in.TabID, dynamic.CoverageOptions{
			URLFilter:       str(in.URLFilter),
			OnlyExecuted:    flag(in.OnlyExecuted),
			IncludeInternal: flag(in.IncludeInternal),
			Summary:         flag(in.Summary),
			WithLines:       flag(in.WithLines),
		})
	})
	add(s, "wrap_calls_add", "Install a call wrap on a named function or constructor; attaches live to open tabs and runs from document_start on future navigations.", func(in struct {
		BrowserID string `json:"browser_id"`
		Name      string `json:"name"`
		Expr      string `json:"expr"`
	}) (any, error) {
		return b.WrapCallsAdd(in.BrowserID, in.Name, in.Expr)
	})
	add(s, "wrap_access_add", "Install a property access wrap on an accessor, data slot, or bare global; attaches live to open tabs and runs from document_start on future navigations.", func(in struct {
		BrowserID string `json:"browser_id"`
		Name      string `json:"name"`
		Expr      string `json:"expr"`
	}) (any, error) {
		return b.WrapAccessAdd(in.BrowserID, in.Name, in.Expr)
	})
	add(s, "wrap_list", "List installed wraps for the browser.", func(in browserIDIn) (any, error) { return b.WrapList(in.BrowserID) })
	add(s, "wrap_remove", "Remove a wrap; it stops recording on future navigations.", func(in struct {
		BrowserID string `json:"browser_id"`
		Name      string `json:"name"`
	}) (any, error) {
		return b.WrapRemove(in.BrowserID, in.Name)
	})
	add(s, "wrap_dump", "Read recorded wrap events for the tab, scoped to the current page load by default.", func(in struct {
		BrowserID      string  `json:"browser_id"`
		TabID          int     `json:"tab_id"`
		Name           *string `json:"name,omitempty"`
		Limit          *int    `json:"limit,omitempty"`
		Tail           *int    `json:"tail,omitempty"`
		Offset         *int    `json:"offset,omitempty"`
		AllNavigations *bool   `json:"all_navigations,omitempty"`
		Summary        *bool   `json:"summary,omitempty"`
	}) (any, error) {
		return b.WrapDump(in.BrowserID, in.TabID, browser.DumpOptions{
			Filter:         str(in.Name),
			Limit:          intVal(in.Limit),
			Tail:           intVal(in.Tail),
			Offset:         intVal(in.Offset),
			AllNavigations: flag(in.AllNavigations),
			Summary:        flag(in.Summary),
		})
	})
	add(s, "wrap_clear", "Clear the tab's wrap records without navigating.", func(in tabIn) (any, error) { return b.WrapClear(in.BrowserID, in.TabID) })
	add(s, "logpoint_add", "Plant a non-pausing logpoint at a 0-based line/col source location; persists across navigations.", func(in struct {
		BrowserID    string  `json:"browser_id"`
		TabID        int     `json:"tab_id"`
		URL          string  `json:"url"`
		Line         int     `json:"line"`
		Col          int     `json:"col"`
		Expr         string  `json:"expr"`
		When         *string `json:"when,omitempty"`
		IncludeStack *bool   `json:"include_stack,omitempty"`
	}) (any, error) {
		return b.LogpointAdd(in.BrowserID, in.TabID, dynamic.LogpointAddOptions{
			URL:          in.URL,
			Line:         in.Line,
			Col:          in.Col,
			Expr:         in.Expr,
			When:         str(in.When),
			IncludeStack: flag(in.IncludeStack),
		})
	})
	add(s, "logpoint_list", "List planted logpoints on the target tab.", func(in tabIn) (any, error) { return b.LogpointList(in.BrowserID, in.TabID) })
	add(s, "logpoint_remove", "Remove a planted logpoint by its id.", func(in struct {
		BrowserID string `json:"browser_id"`
		TabID     int    `json:"tab_id"`
		LPID      string `json:"lp_id"`
	}) (any, error) {
		return b.LogpointRemove(in.BrowserID, in.TabID, in.LPID)
	})
	add(s, "logpoint_dump", "Read recorded logpoint events for the tab, scoped to the current page load by default.", func(in struct {
		BrowserID      string  `json:"browser_id"`
		TabID          int     `json:"tab_id"`
		LPID           *string `json:"lp_id,omitempty"`
		Limit          *int    `json:"limit,omitempty"`
		Tail           *int    `json:"tail,omitempty"`
		Offset         *int    `json:"offset,omitempty"`
		AllNavigations *bool   `json:"all_navigations,omitempty"`
		Summary        *bool   `json:"summary,omitempty"`
	}) (any, error) {
		return b.LogpointDump(in.BrowserID, in.TabID, browser.DumpOptions{
			Filter:         str(in.LPID),
			Limit:          intVal(in.Limit),
			Tail:           intVal(in.Tail),
			Offset:         intVal(in.Offset),
			AllNavigations: flag(in.AllNavigations),
			Summary:        flag(in.Summary),
		})
	})
	add(s, "logpoint_clear", "Clear the tab's logpoint records without navigating.", func(in tabIn) (any, error) { return b.LogpointClear(in.BrowserID, in.TabID) })
	add(s, "scripts_list", "List loaded JavaScript scripts on the target tab; browser-internal and extension scripts are excluded by default.", func(in struct {
		BrowserID       string  `json:"browser_id"`
		TabID           int     `json:"tab_id"`
		URLFilter       *string `json:"url_filter,omitempty"`
		IncludeInternal *bool   `json:"include_internal,omitempty"`
	}) (any, error) {
		return b.ScriptsList(in.BrowserID, in.TabID, str(in.URLFilter), flag(in.IncludeInternal))
	})
	add(s, "script_search", "Search loaded script sources on the target tab and return 0-based line/col matches with snippets.", func(in struct {
		BrowserID       string  `json:"browser_id"`
		TabID           int     `json:"tab_id"`
		Query           string  `json:"query"`
		URLFilter       *string `json:"url_filter,omitempty"`
		Regex           *bool   `json:"regex,omitempty"`
		IncludeInternal *bool   `json:"include_internal,omitempty"`
		MaxMatches      *int    `json:"max_matches,omitempty"`
	}) (any, error) {
		return b.ScriptSearch(in.BrowserID, in.TabID, dynamic.ScriptSearchOptions{
			Query:           in.Query,
			URLFilter:       str(in.URLFilter),
			Regex:           flag(in.Regex),
			IncludeInternal: flag(in.IncludeInternal),
			MaxMatches:      intVal(in.MaxMatches),
		})
	})
	add(s, "userscript_install", "Install a userscript (auto-runs at document_start, main world). The full authoring guide is the resource `skill://userscript/SKILL.md`.", func(in struct {
		BrowserID string  `json:"browser_id"`
		Name      string  `json:"name"`
		File      *string `json:"file,omitempty"`
		Source    *string `json:"source,omitempty"`
	}) (any, error) {
		js, err := installSource(in.File, in.Source, "js")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(js) == "" {
			return nil, errs.Param("source is empty")
		}
		return b.UserscriptInstall(in.BrowserID, in.Name, js)
	})
	add(s, "userscript_list", "List installed userscripts for one browser (name, size).", func(in browserIDIn) (any, error) { return b.UserscriptList(in.BrowserID), nil })
	add(s, "userscript_remove", "Remove a userscript; it stops running on new navigations.", func(in struct {
		BrowserID string `json:"browser_id"`
		Name      string `json:"name"`
	}) (any, error) {
		return b.UserscriptRemove(in.BrowserID, in.Name)
	})
	add(s, "proxy_script_install", "Install a proxy-script (JavaScript hooks) from file or source. The full authoring guide is the resource `skill://proxy-script/SKILL.md`.", func(in struct {
		Name   string  `json:"name"`
		File   *string `json:"file,omitempty"`
		Source *string `json:"source,omitempty"`
		Force  *bool   `json:"force,omitempty"`
	}) (any, error) {
		js, err := installSource(in.File, in.Source, "js")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(js) == "" {
			return nil, errs.Param("source is empty")
		}
		if !flag(in.Force) && st.Scripts.NameExists(st.DataDir, in.Name) {
			return nil, errs.Param("Proxy-script '%s' already installed. Use force to overwrite.", in.Name)
		}
		return p.InstallScript(st.DataDir, in.Name, js)
	})
	add(s, "proxy_script_list", "List installed proxy-scripts (from disk, annotated with live state).", func(struct{}) (any, error) { return p.ListScripts(st.DataDir), nil })
	add(s, "proxy_script_remove", "Remove a proxy-script: live instance + on-disk source.", func(in struct {
		Name string `json:"name"`
	}) (any, error) {
		return p.RemoveScript(st.DataDir, in.Name)
	})

	ruleInstallDoc := "Install a passive-scanner rule slot from file or source into this project's rules dir (.odda/rules/), or with scope='global' into the global rules dir under the odda config home (fires in every project on the machine). Installed rules scan flows captured after the install, never retroactively. With file=<path>, assets names the datasets to copy from next to the rule file into the slot (paths relative to that file; nothing else rides along). rule_disable disables an installed rule without removing it. The full authoring guide is the resource `skill://rule/SKILL.md`."
	add(s, "rule_install", ruleInstallDoc, func(in struct {
		Name   string   `json:"name"`
		File   *string  `json:"file,omitempty"`
		Source *string  `json:"source,omitempty"`
		Assets []string `json:"assets,omitempty"`
		Force  *bool    `json:"force,omitempty"`
		Scope  *string  `json:"scope,omitempty"`
	}) (any, error) {
		src, err := installSource(in.File, in.Source, "js")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(src) == "" {
			return nil, errs.Param("source is empty")
		}
		scope := "project"
		if in.Scope != nil {
			scope = *in.Scope
		}
		if !contains(rules.Scopes, scope) {
			return nil, errs.Param("scope must be one of %s", strings.Join(rules.Scopes, ", "))
		}
		if !flag(in.Force) && r.NameExists(in.Name, scope) {
			return nil, errs.Param("Rule slot '%s' already installed. Use force to overwrite.", in.Name)
		}
		return r.Install(in.Name, src, str(in.File), in.Assets, scope, flag(in.Force))
	})
	add(s, "rule_list", "List every installed rule: slot, scope, and state.", func(struct{}) (any, error) { return r.List(), nil })
	add(s, "rule_remove", "Remove a rule slot.\n\nLive rules stop, past findings remain — the project rules dir by\ndefault, the global rules dir with scope='global'.\n", func(in struct {
		Name  string  `json:"name"`
		Scope *string `json:"scope,omitempty"`
	}) (any, error) {
		scope := "project"
		if in.Scope != nil {
			scope = *in.Scope
		}
		if !contains(rules.Scopes, scope) {
			return nil, errs.Param("scope must be one of %s", strings.Join(rules.Scopes, ", "))
		}
		return r.Remove(in.Name, scope)
	})
	ruleDisableDoc := "Disable an installed rule for this project — a slot name disables every rule in the slot, a rule id disables that one rule. Disabled rules stay installed and listed, stop matching flows captured after the disable, and rule_enable restores them."
	ruleEnableDoc := "Restore a disabled rule — by the slot name or rule id it was disabled under. Its rules match flows captured after the enable."
	add(s, "rule_disable", ruleDisableDoc, func(in struct {
		Name *string `json:"name,omitempty"`
		ID   *string `json:"id,omitempty"`
	}) (any, error) {
		kind, value, err := ruleTarget(in.Name, in.ID)
		if err != nil {
			return nil, err
		}
		return r.Disable(kind, value)
	})
	add(s, "rule_enable", ruleEnableDoc, func(in struct {
		Name *string `json:"name,omitempty"`
		ID   *string `json:"id,omitempty"`
	}) (any, error) {
		kind, value, err := ruleTarget(in.Name, in.ID)
		if err != nil {
			return nil, err
		}
		return r.Enable(kind, value)
	})
	addCtx(s, &mcp.Tool{Name: "fas_guess", Description: "Guess hidden parameters on a captured Flow: replay it with buckets of candidate names and binary-search any differing response down to the single responsible name. Bypasses odda's capture proxy (uses session upstream when configured, otherwise dials direct). Uncapped runs send hundreds of sequential requests and may take several minutes; increase the tool call timeout."}, func(ctx context.Context, in struct {
		FlowID        string   `json:"flow_id" jsonschema:"ID of a captured Flow, a line in .odda/flows/flows.jsonl"`
		Where         string   `json:"where" jsonschema:"which surface to guess: url, body, cookies, or headers"`
		Wordlists     []string `json:"wordlists,omitempty" jsonschema:"paths to wordlist files, one parameter name per line, added to the candidate pool"`
		MaxCandidates int      `json:"max_candidates,omitempty" jsonschema:"cap on the candidate pool; 0 means uncapped"`
		Insecure      *bool    `json:"insecure,omitempty" jsonschema:"override session insecure setting for TLS verification when replaying"`
		DelayMs       int      `json:"delay_ms,omitempty" jsonschema:"pause between requests in milliseconds"`
	}) (any, error) {
		cfg := st.GetConfig()
		res, err := st.FAS.Guess(ctx, fas.GuessInput{FlowID: in.FlowID, Where: in.Where, Wordlists: in.Wordlists, MaxCandidates: in.MaxCandidates, Insecure: flagOr(in.Insecure, cfg.Insecure), ProxyURL: cfg.Upstream, DelayMs: in.DelayMs})
		if err != nil {
			return nil, err
		}
		return res, nil
	})
}

func targetAction(ref *string, x, y *float64, coords func(float64, float64) (map[string]any, error), byRef func(string) (map[string]any, error)) (map[string]any, error) {
	if x != nil || y != nil {
		if ref != nil {
			return nil, errs.Param("Provide either x/y or ref, not both")
		}
		if x == nil || y == nil {
			return nil, errs.Param("Provide both x and y for coordinate mode")
		}
		return coords(*x, *y)
	}
	if ref == nil {
		return nil, errs.Param("Provide either ref or x/y coordinates")
	}
	return byRef(*ref)
}

func ruleTarget(name, id *string) (string, string, error) {
	if (name == nil) == (id == nil) {
		return "", "", errs.Param("Pass exactly one of name or id")
	}
	if name != nil {
		return "name", *name, nil
	}
	return "id", *id, nil
}

func installSource(file, source *string, what string) (string, error) {
	if file != nil && source != nil {
		return "", errs.Param("Provide either file or source, not both")
	}
	if file == nil && source == nil {
		return "", errs.Param("Provide file <path> or source <%s>", what)
	}
	if file != nil {
		return readPayloadFile(*file)
	}
	return *source, nil
}

func readPayloadFile(file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errs.Param("File not found: %s", file)
		}
		return "", err
	}
	return string(data), nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func flag(b *bool) bool { return b != nil && *b }
func flagOr(b *bool, def bool) bool {
	if b != nil {
		return *b
	}
	return def
}
func str(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
func intVal(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

type toolError string

func (e toolError) Error() string { return string(e) }
