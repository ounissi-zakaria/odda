# odda Go port — slice contracts

Temporary working document for the port; deleted at cutover. The Python
implementation under `src/odda/` is the behavioural spec until it is deleted.
`tests/e2e/test_*.py` are the acceptance specs. `CONTEXT.md` is the vocabulary.

## Decisions already made (do not re-litigate)

- One Go binary, module `github.com/ounissi-zakaria/odda`, Go 1.26. cgo only for tree-sitter.
- Tool surface frozen: 55 tools keep names, params, result shapes, error messages. `fas_guess` is one of them. Resources go; three Skills (userscript, proxy-script, rule) replace the rule-guide resource.
- Data dir formats frozen: `flows.jsonl` record shape and field order, flow dir files, `objects/` pool with hardlinks, `ws.jsonl` sidecar, `findings.jsonl`, `.odda/fas/*.jsonl`. `internal/pyjson` renders JSON exactly like `json.dumps(ensure_ascii=False)`; use it for every JSONL line.
- Proxy is hand-rolled (ADR-0012 leniency, ADR-0013 per-line duplicates, ADR-0024 upstream + drain, ADR-0018 capture-before-scripts). One `net.Listener` per browser attributes at accept (ADR-0031 superseded); one ambient listener serves `proxy_url` (browser_id null). WebSocket: `coder/websocket` on both legs, compression negotiated (ADR-0041).
- Proxy-scripts and Rules are JavaScript on goja (`dop251/goja`). Proxy-script hooks: `request(flow)`, `response(flow)`, `websocket_message(flow, message)`; host API `log`, `fs.read`. Rules: `rule.js` exporting `RULES` with today's fields plus `ast`/`dom`/`json` matchers and optional `scan(view, bodySpans)`.
- Scanner engines: `regexp` (RE2) for what it expresses, `dlclark/regexp2` only for RE2-refused patterns (backreferences, lookarounds), one literal-prefilter pass per body, memo per `body_sha256`, in-process worker pool of `min(NumCPU-1, 4)`, forward-only and arrival-time epochs kept. No hyperscan.
- tree-sitter via `github.com/tree-sitter/go-tree-sitter` + `github.com/tree-sitter/tree-sitter-javascript` only. jsluice is dropped; its URL extraction is ported (the secret harvest is dropped with `secrets.jsonl`) to `ast` queries as a deliberate superset (ADR-0053): the corpus gate asserts every jsluice link is kept and byte parity outside an allowlist of files where jsluice's 2023 grammar mis-lexes.
- FAS merged: one in-process Flow event feeds scanner and Harvest; store keeps `words.jsonl`, `candidates.jsonl`, `links.jsonl`, `runs.jsonl`; `secrets.jsonl` and `.lock` go; Words enter the pool Param-Miner style (see FAS section); `guess` replays through odda's send stack, dials direct, sends are not recorded as Flows.
- Node driver: thin JS shim over `patchright` npm (pinned exact), newline JSON-RPC over stdio, one process per MCP session, `go:embed`ed under `internal/driverjs/`. Chrome args live in Go (`internal/chromeargs`, ported from `chrome_args.py`).
- Version stays 0.x: 0.65.0 at cutover, one source (`internal/version`).
- Coding rules: no prose comments or doc comments in Go; `// See ADR-NNNN.` pointers only. Tool descriptions are the only doc-shaped strings. `gofmt` clean, `go vet` clean. Error messages that tests pin stay byte-identical. No new dependencies beyond those named here without listing them in your report.

## Shared packages (already written, do not edit)

- `internal/pyjson`: `Obj`, `Pair`, `Marshal`, `MarshalLine`, `FormatFloat`.
- `internal/httpx`: `Header`, `Headers` (ordered, duplicates kept; `Get/GetAll/Has/Set/Add/Remove/Clone/ContentType/ContentEncoding/ContentLength/IsChunked`), `Request{Method, Version, Target, Scheme, Host, Port, Headers, Body, RawHead}` with `Path()`, `DecodeBody()`, `Text()`, `SetText()`; `Response{Version, StatusCode, Reason, Headers, Body, RawHead}` with the same helpers; `ReadHead(br, max)`, `ParseHead`, `ParseRequestHead`, `ParseResponseHead`, `ReadBody(br, headers, allowEOF)`, `FormatRequestHead(method, target, version, headers, body)`, `FormatResponseHead(version, code, reason, headers)`, `DecodeContentEncoding`, `SplitHostPort`, `ASCIIReplace`.
- `internal/flowstore`: `Writer` (`NewWriter(dataDir)` then `Init()`; `AllocFlowID`, `WriteRequest`, `WriteMeta`, `WriteResponse(ResponseInput)`, `WriteError`, `WriteWSMessage`, `WriteWSClose`, `SetObserver(func(Record))`), `Record` (the `flows.jsonl` line), `RequestMeta`, `Capture` (`NewCapture(w)`; `Request(req, browserID, scheme, port)` → flow id; `Response(flowID, resp, ws)`; `Error(flowID, msg)`; `ConnectError(req, browserID, msg)`; `WSMessage`, `WSClose`), `ReadRecords(dataDir)`, `ReadFlow(dataDir, id)`, `Latin1Decode`, `UTF8Replace`, `Now`, `ValidFlowID`, `MimeToExt`.
- `internal/paths`: `ConfigHome()`, `BaseProfileDir()`, `GlobalRulesDir()`, `ProjectDataDir()`.
- `internal/config`: `Config{MaxBrowsers, StaleBrowserTimeout, VNCBind}`, `Load(Overrides, globalPath, projectPath)`, `Defaults()`, `ConfigError`.
- `internal/errs`: `BrowserOperationError`, `ToolParamError`, `errs.Browser(...)`, `errs.Param(...)`, `errs.IsAnticipated`.

## Package ownership

| Package | Owner | Ports from |
|---|---|---|
| `internal/exchange`, `internal/proxy`, `internal/proxyscript` | proxy agent | `proxy.py`, `proxyscript.py`, mitmproxy behaviours in ADR-0012/0013/0024/0041 |
| `internal/driver`, `internal/driverjs` | driver agent | the Playwright surface used by `browser.py` (list below) |
| `internal/browser`, `internal/display`, `internal/chromeargs`, `internal/dynamic` | browser agent | `browser.py`, `userscript.py`, `wrap.py`, `logpoint.py`, `coverage.py`, `vdisplay.py`, `chrome_args.py`, vendored `src/odda/novnc/` |
| `internal/request` | request agent | `request/*.py` |
| `internal/ast`, `internal/scanner`, `internal/rules` | scanner agent | `scanner/*.py`, `rule-guide.md` |
| `internal/fas` | FAS agent | `fas-import/internal/{fas,guess,harvest,store,words}` (flowstore and watcher are deleted) |
| `internal/testfix` | fixtures agent | `tests/e2e/conftest.py` servers, `tests/e2e/fixtures/*.py` |
| `internal/mcp`, `internal/skills`, `cmd/odda`, `internal/version` | integrator | `mcp.py`, `cli.py` |
| `tests/e2e` | each slice owner ports its modules (table below) | `tests/e2e/test_*.py` |

Nobody edits another owner's package. A missing shared helper goes into your own package; if it truly belongs elsewhere, say so in your report.

## Contracts

### exchange (proxy agent writes, everyone may import)

```go
type Exchange struct {
    ID         int64
    Request    *httpx.Request   // live, hooks may mutate
    Response   *httpx.Response  // live, hooks may mutate; nil until the upstream answered
    BrowserID  *string          // attribution from the listener; nil on the ambient listener
    Scheme     string           // "http" | "https"
    Metadata   map[string]any   // hook-visible scratch space
    ClientAddr string
    ServerAddr string
    Err        error
    WS         bool
    FlowID     string
    StartTime  time.Time
}
type WSMessage struct { From, Opcode, Content string } // From: "client"|"server"; Opcode: "text"|"binary"
```

### proxy (proxy agent)

```go
type Options struct {
    Capture *flowstore.Capture // never nil
    Chain   Chain              // may be nil
    CARoot  string             // directory for the generated CA (ca.crt / ca.key), created on demand
}
type Chain interface {
    Request(*exchange.Exchange) error
    Response(*exchange.Exchange) error
    WSMessage(*exchange.Exchange, exchange.WSMessage) error
}
func New(opts Options) (*Proxy, error)        // starts the ambient listener on 127.0.0.1:0
func (p *Proxy) URL() string                  // "http://127.0.0.1:PORT", the ambient listener
func (p *Proxy) Listen(browserID string) (string, error)   // new per-browser listener; returns its URL
func (p *Proxy) Unlisten(url string) error
func (p *Proxy) SetUpstream(rawURL, auth string) error     // drains live client connections after the swap
func (p *Proxy) ClearUpstream() error
func (p *Proxy) Upstream() (url, auth string, ok bool)
func (p *Proxy) Close() error
```
Rules: the ambient listener exists from `New` and never goes away; per-browser listeners are created before Chrome launches and closed at browser close. Capture happens before any hook runs (pristine bytes). `Proxy-Authorization` is stripped before hooks see the exchange and never appears in captures. Loopback bypass: Chrome gets `--proxy-bypass-list=<-loopback>` from the browser side; the proxy itself always accepts. Upstream auth is Basic only; `user:pass@host` URLs are rejected the way `proxy.py` does.

### proxyscript (proxy agent)

`*proxyscript.Manager` satisfies `proxy.Chain`. Port of `proxyscript.py`: `Install(dataDir, name, source string, fromFile bool, force bool)`, `List(dataDir)`, `Remove(dataDir, name)`, `RestoreOnBoot(dataDir)` with per-slot failure containment. Hooks are optional top-level functions in `script.js`; a hook error is logged and the exchange passes unmodified; every hook call runs under a timeout (5 s). Host API inside goja: `log.info/warn/error(...)`, `fs.read(path) → string`, and the `flow` object exactly as CONTEXT.md's Proxy-script entry and the Q26 decision describe: `flow.request`/`flow.response` (`method`, `url` as `{scheme, host, port, path, query}`, `httpVersion`, `statusCode`, `headers` with `get/getAll/set/add/remove`, `body` bytes, `text`), `flow.metadata`, `flow.clientAddr`, `flow.serverAddr`, `flow.browserId`, `flow.respond(status, headers, body)`, `flow.error`.

### driver (driver agent)

Go client of the Node shim. One `Client` = one node process.

```go
func Start(ctx context.Context) (*Client, error)   // materializes the embedded driver if needed, spawns node
func (c *Client) Close() error
type LaunchOptions struct { UserDataDir, ExecutablePath, ProxyServer string; Args []string; Env map[string]string }
func (c *Client) LaunchPersistentContext(ctx context.Context, o LaunchOptions) (*Context, error)
func (c *Context) Close() error
func (c *Context) NewPage() (*Page, error)
func (c *Context) Pages() ([]*Page, error)
func (c *Context) OnPage(func(*Page)) (off func())
func (c *Context) NewCDPSession(p *Page) (*CDPSession, error)
func (c *Context) NewBrowserCDPSession() (*CDPSession, error)
type Cookie struct { ...fields Playwright returns... }
func (c *Context) Cookies(urls ...string) ([]Cookie, error)
func (c *Context) ClearCookies(opts ClearCookiesOptions) error   // Name, Domain, Path, optional
func (c *Context) AddCookies([]Cookie) error
type CDPSession struct{}
func (s *CDPSession) Send(method string, params map[string]any) (map[string]any, error)
func (s *CDPSession) On(event string, fn func(params map[string]any)) (off func())
func (s *CDPSession) Detach() error
type Page struct{}
func (p *Page) URL() (string, error); Title() (string, error); IsClosed() bool; Close() error
func (p *Page) Goto(url string, timeout time.Duration, waitUntil string) (*Navigation, error)
func (p *Page) Evaluate(expression string) (any, error)            // isolated_context=False semantics
func (p *Page) WaitForFunction(fn string, arg any, timeout time.Duration) error
func (p *Page) Screenshot(otype string) ([]byte, error)             // "jpeg" | "png"; viewport only
func (p *Page) AriaSnapshot(o AriaSnapshotOptions) (string, error)  // Mode, Depth *int, Boxes bool
func (p *Page) DevicePixelRatio() (float64, error)
func (p *Page) MouseClick(x, y float64) error; MouseMove(x, y float64) error
func (p *Page) LocatorByAriaRef(ref string) *Locator               // Click/Fill/Hover/SetInputFiles with timeout
func (p *Page) On(event string, fn func(params map[string]any)) (off func()) // "framenavigated", "close", "dialog"
func (p *Page) AcceptDialog(id string, promptText string) error; DismissDialog(id string) error
```
The shim (`internal/driverjs/shim.js`) exposes exactly these as named operations; the Go side never speaks Playwright's own protocol. Dialogs stay open: the shim registers a no-op `dialog` listener so Playwright never auto-dismisses, and reports each dialog with an id. `package.json` pins `patchright` to an exact version; `node_modules` is committed so `go:embed all:driverjs` works from a fresh clone. The driver is Chromium-only and uses the Chrome on PATH (`executablePath`), never Playwright's browser download.

### browser (browser agent)

`browser.Manager` mirrors the tool handlers' needs in `mcp.py`; method names match tool names in Go form (`OpenBrowser`, `CloseBrowser`, `ListBrowsers`, `ListTabs`, `OpenTab`, `CloseTab`, `HandleDialog`, `Navigate`, `Eval`, `WaitFor`, `Screenshot`, `PageSnapshot`, `PageFind`, `PageClick`, `PageFill`, `PageHover`, `PageUpload`, `EventListeners`, `CookiesList`, `CookiesClear`, `CookiesSet`, `CoverageStart`, `CoverageSnapshot`, `CoverageStop`, `WrapCallsAdd`, `WrapAccessAdd`, `WrapList`, `WrapRemove`, `WrapDump`, `WrapClear`, `LogpointAdd`, `LogpointList`, `LogpointRemove`, `LogpointDump`, `LogpointClear`, `UserscriptInstall`, `UserscriptList`, `UserscriptRemove`). Each returns the same shape the Python handler returns (as `map[string]any` built with `pyjson.Obj` where it reaches disk, plain maps otherwise) and raises `errs.Browser`/`errs.Param` with the Python messages. Construction: `NewManager(cfg config.Config, drv *driver.Client, proxy ProxyLister, dataDir string)` where `ProxyLister` is `interface{ Listen(browserID string) (string, error); Unlisten(url string) error }`. Record layout under `dataDir/browsers/<id>/` is unchanged. `display.New(cfg.VNCBind)` spawns Xvnc and serves the vendored noVNC (moved to `internal/display/novnc/`, embedded) over a Go TCP↔WebSocket pipe. `chromeargs.Build(...)` is the `chrome_args.py` list.

### request (request agent)

Port of `request/*.py` as `request.Clone(dataDir, flowID, name, force)`, `request.New(...)`, `request.Send(...)`, `request.SendPipeline(...)`, `request.SendRepeat(...)`, returning the Python result dicts (`map[string]any` / `[]any`) and recording flows exactly as Python does (request dirs pre-written, errors as error flows). H2 sends use `golang.org/x/net/http2`'s `Framer` for the last-byte single-packet technique. Additionally expose a replay client for FAS:

```go
type Target struct { Scheme, Host string; Port int; IsH2 bool }
type ReplayOptions struct { Insecure bool; Timeout time.Duration; ProxyURL string }
func NewReplayClient(o ReplayOptions) *ReplayClient
func (c *ReplayClient) Send(ctx context.Context, t Target, raw []byte) (*httpx.Response, []byte /*raw head bytes*/, error)  // keep-alive reuse per target, ALPN pinned
func (c *ReplayClient) Close() error
```
`sends` never touch the proxy or the upstream; nothing is recorded unless the `Send*` functions say so.

### ast / scanner / rules (scanner agent)

```go
package ast
type Language string // ast.Javascript
func Parse(lang Language, src []byte) (*Tree, error)
type Match struct { Pattern int; Captures []Capture } ; type Capture struct { Name string; Start, End int; Text string }
func (t *Tree) Query(q string) ([]Match, error)
func (t *Tree) Close()
```
```go
package scanner
type Severity string // "info"|"low"|"medium"|"high"|"critical"
type Evidence struct{ Where string; Offset int; Detail string }
type Finding struct{ RuleID, FlowID string; Severity Severity; Title string; Evidence []Evidence; Refs []string }
type Rule struct {  // mirrors the Python dataclass; matchers may be regex strings or matcher objects
    ID string; Severity Severity; Title string; Refs []string
    Schemes, ContentTypes []string; Statuses []int; BrowserOnly, RequestBrowserOnly bool
    Body, Headers, RequestQuery, RequestHeaders []string   // regex patterns
    AST []ASTMatcher; DOM []DOMMatcher; JSON []JSONMatcher  // structural matchers
    Scan func(view *FlowView, bodySpans [][]Span) ([]Finding, error) // nil = declarative
    BodyCorpus []string
}
type FlowView struct { /* Record, Request, RequestMethod, RequestPath, RequestQuery, RequestHeaders, ResponseHeaders, Body, BodyBytes, ContentType, IsBrowser, DataDir */ }
type Scanner struct{}
func New(dataDir string) *Scanner
func (s *Scanner) Observe(rec flowstore.Record)          // enqueue; arrival-time epoch snapshot
func (s *Scanner) Run(ctx context.Context)               // drain loop; exits on ctx
func (s *Scanner) Register(rules ...*Rule) error; func (s *Scanner) Deregister(ids ...string)
func (s *Scanner) Benchmark... // a Go benchmark + test: 10 MB JS body through the retirejs corpus
```
```go
package rules
type Manager struct{}
func NewManager(dataDir string, scanner *scanner.Scanner) *Manager
func (m *Manager) Install(scope, name, source string, fromFile bool, force bool) (map[string]any, error)
func (m *Manager) Remove(scope, name string) (map[string]any, error)
func (m *Manager) List() ([]map[string]any, error)
func (m *Manager) Disable(kind, target string) (map[string]any, error) ; Enable(kind, target string)
func (m *Manager) RestoreOnBoot() error
```
Rule slots are `rule.js` (goja) exporting `RULES`; the loader validates the same way `userrules.py` does and reports the same error shapes. A slot may carry assets beside the file (`rule_install` from a path copies non-JS siblings). The retirejs fixture slot is ported to `rule.js` as the dataset-rule reference implementation. `goquery` backs `DOMMatcher{Selector string; ...}`; `JSONMatcher{Path string; ...}` matches JSON bodies by path.

### fas (FAS agent)

```go
type FAS struct{}
func New(dataDir string, replays *request.ReplayClient) (*FAS, error)
func (f *FAS) Observe(rec flowstore.Record)                 // Harvest: words, candidates (+observed flag values), links; dedupe per (host, body_sha256)
func (f *FAS) Guess(ctx context.Context, in GuessInput) (RunResult, error)  // same input/output shapes as the odda-fas tool
```
Pool order (Param Miner): target response keys → method-flip keys (non-GET, one extra request) → keys from all harvested JSON responses ranked by overlap then shortest-first → words (target response headers, body, target request, all harvested HTML keys, all harvested Words; header mode: lowercase `[a-z0-9_-]` only, leading `_-` stripped; dedupe; truncate 32) → operator wordlists → basic list (`params` or `headers` minus boring) → `wafparams`; flag-valued keys probed first with their value; `max_candidates` caps. Engine untouched (ADR-0007 of odda-fas).

### testfix (fixtures agent)

Go helpers under `internal/testfix` (written; import them, do not re-derive): `DynServer(t)` (HTTPS h1+h2, `?body=&status=&header=&gzip=1`, websocket echo; `DynServerWithRaceDir(t, dir)` adds `?race=<id>`), `WSEchoPlain(t)`, `EchoPathH2Server(t, cert, key)` (echoes `:path` verbatim), `WSHeaderH2Server(t, cert, key)` (h2 header value with a leading space), `SlowLoadServer(t, siteDir)`, `CloseAfterFirstServer(t)`, `CloseWithoutResponseServer(t)`, `ForwardProxy(t, logPath, requireAuth)`, `H2CookieClient(t, proxyURL, host, port, path)` (two cookie fragments through the proxy), `SelfSignedCert(t) (cert, key)`, `TempConfigHome(t)` (temp `ODDA_CONFIG_HOME` with an empty `chrome-profile`), `Curl(t, url, proxy, extra...)` (`CurlResult{Stdout, Stderr, ExitCode}`), `FileServer(t, dir)`, `FixtureSite(t, filenames, indexBody)` (`Path == "/site1"`), `FixturesDir()`. Every `*Server` has `Port`, `Path`, `Base()`, `TLSBase()`, `Stop()`.

## e2e module ownership (port intent, one Go test file per Python module, same slug)

- proxy agent: 05_flow_capture, 13_transport, 15_http2_ws_header, 16_http2_cookie_fragments, 18_proxy_scripts, 25_upstream_proxy, 28_browser_attribution (attribution half), 34_connect_error_flows, 35_websockets
- driver/browser agents: 00_session, 01_browser, 02_userscripts, 03_targeting_errors, 04_tab_lifecycle, 08_request_send_extra (browser half only, coordinate), 09_coverage, 10_wrap, 11_logpoint, 12_page_interaction, 14_per_browser_scope, 17_navigate_wait_until, 23_dialogs, 24_page_find, 26_snapshot_depth_note, 27_snapshot_diff, 29_cookies, 36_config
- request agent: 06_request_clone, 07_request_send_h1, 08_request_send_extra, 19_request_send_pipeline, 20_request_repeat, 21_request_concurrent_multiname, 22_request_send_h2_line_terminator
- scanner agent: 30_scanner, 31_fastscan_parity, 32_scanner_memo, 33_scoped_rules

The e2e harness (`tests/e2e/harness_test.go`: in-process MCP client over the server, per-test data dir and config home, `call`, `waitFlow`, `openBrowser`, `navigate`) is written by the integrator once `internal/mcp` exists; until then write package-level tests in your own package and keep the e2e port as `tests/e2e/<slug>_test.go` drafted against the harness API described in `harness.md` next to this file.

## Working rules

- Read the Python spec files fully before porting; keep behaviour, messages and result shapes identical unless this document says otherwise.
- Tests at the seams: your package's public API, and the e2e modules listed for you. Red → green per slice; never a whole-suite run while others work — run your own test files only.
- Chrome tests need real Chrome, Xvnc and Node: all on PATH on this machine. Keep Chrome instances short-lived; never use the repo's `.odda/` or the real `~/.config/odda` — always temp dirs via `ODDA_CONFIG_HOME` and a temp cwd.
- Do not commit. Report: public API summary (so the integrator can wire it), test commands and their results, every deviation from the Python behaviour and why, every new dependency.
