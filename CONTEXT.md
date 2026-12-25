# odda

## Language

## Harness integrations

**Harness**:
An external coding-agent tool that connects to odda as an MCP client (OpenCode, pi, omp, Claude Code). The harness spawns `odda mcp` per agent session; one MCP process is one odda session with its own Chrome, proxy, and data dir. Config is one MCP-server entry in the harness's own config file — odda ships nothing into harness config trees.
_Avoid_: host, agent runner, editor, IDE

**MCP session**:
One `odda mcp` process, spawned by a harness, from initialize to shutdown. The session owns the proxy, the browser manager, and the flow store; per-session isolation means nothing crosses session boundaries. Tearing the session down (client disconnect, harness exit) tears down its browsers and proxy.
_Avoid_: server instance, odda server, daemon

## Storage locations

**Data dir**:
`.odda/` under the MCP process's working directory — holds persisted project state: `flows/`, `objects/`, `requests/`, `browsers/`, `rules/`, `proxy-scripts/`, `scanner/`, `fas/`, plus the project `config.toml` (the project level of **Configuration**). Created lazily on the first state-producing call (browser open, request clone, etc.), not when the session starts; an operator or agent may place `config.toml` beforehand. Absent until odda is actually used; read-only calls (`proxy_url`, `config_get`, `config_reload`) and `odda://version` reads never create it.
_Avoid_: project dir, state dir, .odda dir

**Config home**:
The machine-global state root of odda: `~/.config/odda`, unless the `ODDA_CONFIG_HOME` environment variable redirects it. Holds the Base profile, the Global rules dir, and the global `config.toml` (the machine-wide level of **Configuration**) — shared by every project and MCP session on the machine.
_Avoid_: config dir, odda home, global dir

**Configuration**:
The six settings governing an MCP session — `max_browsers`, `stale_browser_timeout`, `vnc_bind`, `insecure`, `upstream`, and `ignore_hosts` — resolved across two disk-backed levels in ascending precedence: Config home `config.toml` and Data dir `config.toml`. Each level replaces keys strictly, except `append_ignore_hosts`, which appends to the inherited `ignore_hosts` list (deduplicated) without replacing it. Loaded at boot and reloaded live via `config_reload`; there are no ephemeral session-only overrides.
_Avoid_: session configuration, runtime options, server settings, preferences

**Flow**:
One captured HTTP exchange — a request, its response (or network error, including a failed CONNECT tunnel whose upstream resolution or connection failed) — recorded as a read-only directory under the Data dir (named by the flow id) plus one line in the flows index (`flows.jsonl`). Written exactly once, when the exchange completes, stamped with its UTC ISO-8601 completion time (`ts`); attributed to the Browser whose listener accepted it, when it rode one. Traffic to hosts matching `ignore_hosts` passes through the proxy without MITM or capture and produces no Flow (nor Object, error Flow, scanner finding, or FAS harvest). A 101 WebSocket handshake is a Flow too — whether proxied or opened directly by single-name `request_send` — its index line carries `"ws": true` and the socket's messages stream into its WebSocket sidecar.
_Avoid_: transaction, request/response pair, capture entry, traffic entry

**Object**:
The one stored copy of byte-identical captured content. Flows reference Objects rather than storing their own copies; identical content in many Flows is one Object.
_Avoid_: blob, saved body, content-addressed file

**WebSocket sidecar**:
The per-socket message log `flows/<id>/ws.jsonl` inside a Flow directory: one line per WebSocket message — direction (`from`: `client`|`server`), payload type (`opcode`: `text`|`binary`), the decoded `content`, a `ts`, and `"injected": true` on messages sent via `ws_send` (omitted on passive browser/server traffic) — ending in one close record (`type: close`, with `code`, `reason`, `closed_by_client`). Text frames store raw UTF-8; binary frames are latin-1-escaped, a bijective byte↔code-point mapping: every byte round-trips via `content.encode("latin-1")`, and ASCII embedded in binary payloads stays grep-able like every other stored byte. Appended live while the socket streams, sealed read-only at close; uncapped, like HTTP bodies. Messages ride no index line, so the scanner never sees them (the ADR-0034 hook fires on index appends only).
_Avoid_: ws log, message stream, socket dump

## Browser sessions

**Browser identifier**:
A five-letter lowercase token (`a`–`z`) that names one Browser. A token is never assigned to a different Browser than the one that first claimed it: flows and per-browser storage outlive the MCP session that created them, so a token from a past session must never name a new browser — but the same Browser keeps its token forever and can be reopened. Tool input is case-insensitive and normalized to lowercase; odda always emits lowercase. The scope key for per-browser state (installed Userscripts, userscript extension).
_Avoid_: browser number, session browser id, numeric id

**Browser record**:
The durable, per-project form of a Browser: a directory under the Data dir holding the browser's persistent Chrome profile and its per-browser state (Userscripts, userscript extension). Created at the browser's first open; survives close and MCP session teardown; a directory without the profile is not a record. Its states are open (a Chrome is running on its profile, in this or another session) and closed (none is; it can be opened).
_Avoid_: saved browser, browser folder, browser entry

**Base profile**:
The global seed Chrome profile at `chrome-profile` under the odda config home (`~/.config/odda` unless `ODDA_CONFIG_HOME` redirects it), built once by the `init-chrome-profile` helper. Copied into a Browser record when the browser is first created — never on reopen — so every record diverges from the seed with use.
_Avoid_: template profile, master profile, default profile

**Cookie jar**:
The full cookie set of one Browser: browser-scoped state living in the Browser record's Chrome profile, not per-tab state. Includes the cookies page JavaScript can neither read nor change (httpOnly, and those outside the page's domain/path) — which is why cookie state has its own tools rather than riding on `eval`. Survives close, reopen, and MCP session teardown with the record; clearing deletes permanently for that Browser.
_Avoid_: cookie store, cookie storage, browser cookies

**Virtual display**:
The odda-owned screen one open browser runs on, from open to close: an Xvnc (X server and VNC server in one process) plus odda's built-in noVNC web server, spawned per browser. Identified by the endpoints odda reports — `vnc://…` for a native client (loopback-only), `http://…/vnc.html` for a browser tab (binds the operator-configured address, default localhost); connecting shows exactly that browser, which is the whole identification story (nothing in the page marks it). Dies with the browser; a closed Browser record has none. Never the user's desktop. See ADR-0040.
_Avoid_: hidden display, VNC display, screen, headless display

**Viewport**:
Launch-time behavior of every browser: the page sizes to the Chrome window and reflows on resize, with no fixed viewport override; the window is pinned to the virtual display's 1440×900 geometry, so screenshots and coordinates stay deterministic. See ADR-0039 and ADR-0040.
_Avoid_: responsive mode, window-fit layout

**Stale close**:
The automatic closure of an open Browser that no tool call has targeted for the configured `stale_browser_timeout` (off by default). Only targeted calls count as interaction — `browser_list` and unfiltered `tabs_list` probe without touching, and page-side traffic is not the agent's attention. Like any close, the Browser record survives and can be reopened.
_Avoid_: idle kill, janitor sweep, timeout close

## Page interaction

**Page interaction**:
Driving the browser to trigger behavior — clicking, filling, hovering, uploading, and snapshotting the page to find targets. The agent uses Page interaction standalone for browser automation, or as the trigger step before Dynamic analysis (snapshot to find the target, click/fill/upload to trigger, then Wrap/Coverage/Logpoint to observe what happened).
_Avoid_: browser action, actuation, page automation, interaction layer

**Snapshot**:
A text serialization of the page's accessibility tree returned by the `page_snapshot` tool. Lists page elements with their roles, names, and their per-element **Ref** in `[ref=eN]` tags. Reaches into iframes transparently (iframe elements get refs of the form `f<frameSeq>e<elemNum>`). Always the whole page — never a subtree; capping render depth or asking for element boxes yields still just a Snapshot. A depth-capped Snapshot announces its cap: lines at the cut carry the hidden subtree depth and the result notes the tree's real depth, so a partial tree is never mistaken for the whole page. The agent reads the snapshot to find elements, uses **Find** to search it without pulling the whole tree, or **Diff** to re-read only what changed; the tree behind all three is never filtered.
_Avoid_: aria snapshot, accessibility tree, page snapshot, DOM dump

**Find**:
A search over a freshly taken Snapshot: the agent supplies a regex, odda returns the matching regions with surrounding context and their Refs — not the whole tree. The cheap way to locate a target, and its Ref, on a large page. Opt-in narrowing of what the agent reads; the Snapshot itself stays unfiltered.
_Avoid_: snapshot grep, search, filter

**Diff**:
A re-read of a Snapshot that returns only what changed since the tab's previous same-depth Snapshot: `-` lines from the previous render, `+` lines from the fresh one (their refs are the fresh, actionable ones), each hunk headed by its ancestor path. Unchanged content is never re-sent; nothing changed returns a one-line sentinel rather than an empty result. Every `page_snapshot` becomes the new baseline for its depth; navigation clears a tab's baselines, and **Find** never touches them. A Diff with no baseline (first call, or first after navigation) returns the whole tree, announced as such.
_Avoid_: delta, incremental snapshot, change report

**Ref**:
A short-lived name (`eN`, or `f<frameSeq>eN` inside an iframe) for one element in a snapshot. The agent passes `eN` as the `ref` parameter to `page_click`, `page_fill`, `page_hover`, and `page_upload` to identify the target; odda resolves it to the element it named in that Snapshot. A ref is valid as long as its element remains in the DOM; if the element is removed (SPA content swap, navigation), the action errors cleanly. Re-snapshot to discover refs for new elements; existing refs continue to work without re-snapshotting.
_Avoid_: element reference, aria-ref, handle, snapshot ref, locator

**Coordinate targeting**:
The alternative to Ref for `page_click` and `page_hover`: the agent passes viewport coordinates (`x`/`y`, CSS pixels from the viewport's top-left) instead of a ref, and odda dispatches a raw trusted mouse event at that point — no element resolution, no actionability checks, no timeout. The event lands on whatever renders there (iframes included); clicking empty space succeeds as a no-op, and the result's `target` names the element the point lands on (tag, `#id`, classes) — a point outside the body's box lands on `html`. Coordinates come from a Snapshot's element boxes, a screenshot, or a `getBoundingClientRect` read. Use it when the a11y tree can't name the target: canvas, custom hit-testing, elements behind overlays, deliberate off-center clicks.
_Avoid_: pixel targeting, mouse targeting, coord click, position click

**File chooser**:
A protocol-intercepted `<input type="file">` picker request on a tab. Every tab intercepts file choosers from creation so no native OS file picker ever opens (neither on the user's desktop nor in the Virtual display). Unlike a **Dialog**, a pending file chooser is non-blocking — the page is not frozen, same-tab tools keep working, and accidental triggers can be ignored. At most one pending file chooser is held per tab until fulfilled or cancelled via `page_upload` (without `ref`), replaced by a newer chooser on that tab, cleared by main-frame navigation, or discarded on tab/browser close. Triggering actions (`page_click`, `eval`, `dialog_handle`) report the opened chooser (`multiple` and, when present, `accept`) inline on their result.
_Avoid_: file picker, upload dialog, file dialog, OS picker

**Screenshot**:
A JPEG of a tab's viewport returned by the `screenshot` tool — pixels for reading visual layout, the counterpart of a **Snapshot** (which names actionable elements). An annotated Screenshot draws a numbered marker on every **Ref**'s bounding box, and the response carries a CSV legend mapping each marker to its ref and viewport box — the visual counterpart of a Snapshot's boxes, pairing pixels with refs and coordinates for **Coordinate targeting**; markers are per-capture labels sharing the image's lifetime, not Refs. Annotation is drawn onto the captured pixels, never by injecting anything into the page. The written path is always the result's first text block; the pixels are additionally returned inline by default, with `return_image=False` collapsing the result to the path (plus the legend when annotating).
_Avoid_: picture, screen capture, page image, overlay, ref overlay, labeled screenshot, snapshot (reserved for the accessibility-tree Snapshot)

## Dynamic analysis

**Dynamic analysis**:
Observing JavaScript execution in progress — recording what code does as it runs, with the intent to observe rather than modify.
_Avoid_: trace, analyze-js, instrumentation

**Userscript**:
A JS helper that auto-runs at `document_start` on every navigation, before the page's own scripts, in the main world. Installed via the `userscript_install` tool and re-injected on every page load. odda ships built-in default userscripts. Scope: per-browser, not shared across browsers; an agent opening a fresh browser starts with only the default userscripts.
_Avoid_: content script, extension script, injected helper, hook

**Logpoint**:
A placed observation at a source location the agent identifies by script URL and 0-based line/column (discoverable via `scripts_list` and `script_search`). odda plants a non-pausing `Debugger.setBreakpointByUrl` whose condition evaluates an expression (with optional `when` filter and `include_stack`) in the paused-then-immediately-resumed frame's scope. The page never stops. Expression syntax is validated at install time, resolved breakpoint locations are returned, and URL mismatches include loaded-script suggestions. Logpoints persist across navigations until explicitly removed; `logpoint_dump` scopes to the current page load by default (`all_navigations: true` includes pre-redirect records). Logpoints do not survive tab close — they are per-tab-session, not durable. Scope: same frame as the Debugger domain already enabled on (main frame and same-origin iframes). Cross-origin iframes and worker contexts are out of scope.
_Avoid_: breakpoint, tracepoint, watchpoint, probe

**Coverage**:
An aggregate query over a browsing context — start it, do the thing, snapshot or stop, read back per-block hit counts (excluding browser-internal and extension scripts by default; filterable by `url_filter`, `only_executed`, `delta`, `summary`, and `with_lines`). The recording window spans navigations: odda drains coverage before navigations inside `[start, stop]` so counts accumulate across page loads. Scope: main frame and same-origin iframes in a tab. Cross-origin iframes and worker contexts are out of scope.
_Avoid_: probe, profile, execution map, wrap

## Request crafting

**Multi-name pipeline**:
The sequential mode of `request_send` when two or more names are given: one HTTP/1.1 connection, requests sent and responses read in order, connection kept open across sends. Serves same-connection attacks (response-queue poisoning, CL.0 confirmation, H1 request smuggling). `pipelining` switches to send-all-then-read-all (true H1 pipelining) for victim-consumption smuggling. Single-name `request_send` (one name, no `repeat`) is a separate, frozen single-shot contract, not a pipeline.
_Avoid_: pipeline, request pipeline, send pipeline

**Concurrent send**:
The concurrent mode of `request_send`, used for race-condition / limit-overrun attacks where N requests must arrive at the server near-simultaneously to slip through a check-then-write window. Two input shapes: `repeat: N` (one request, N copies — the limit-overrun and rate-limit-bypass pattern) and multi-name over HTTP/2 (N different requests as concurrent streams — the multi-endpoint race pattern). HTTP/2 uses stream multiplexing with the last-byte single-packet technique (all N HEADERS frames in one TLS record) so the requests arrive atomically; HTTP/1.1 cannot multiplex on one connection, so `repeat` opens N parallel connections. Distinct from the Multi-name pipeline, which is sequential and HTTP/1.1-only.
_Avoid_: race send, parallel send, single-packet send, stream multiplex

**Wire-faithful**:
An HTTP/1.1 request file whose bytes go on the socket verbatim. The parser extracts metadata (method, path, Content-Length, Host) only for bookkeeping; the file is the wire bytes. A byte sequence in an H1 `Host` value already goes on the wire as-is — no framing knob is needed or meaningful for H1.
_Avoid_: verbatim, raw-send, byte-accurate

**Frame-source**:
An HTTP/2 request file that is parsed into header values and translated to H2 frames; the file's bytes never touch the socket. The file is a source for frame construction, not a wire transcript. This is why the line terminator is load-bearing for H2 (it determines how odda splits the file into header values, which determines what bytes land in each frame) and meaningless for H1 (wire-faithful — the file is the wire bytes). The H1-shaped text with `Host` is odda's input syntax for the `:authority` pseudo-header (RFC 9113 §8.3.1 forbids `Host` in H2; odda translates `Host` → `:authority` at send time), not a wire transcript.
_Avoid_: H2 source, frame input, pseudo-header source

**Line terminator**:
The byte sequence ending a header line in the request file, stored in `meta.json` (`line_terminator`, default `\r\n`) and set at `request_new` time. The block terminator (header/body separator) is always two line terminators. Only honored for frame-source (HTTP/2) request files; ignored on HTTP/1.1 (wire-faithful — the file is the wire bytes, no re-framing). Lets an agent put a literal CRLF inside a pseudo-header value (e.g. a `:path` of `/foo\r\nX-Evil: yes` for H2→H1 downgrade smuggling) by setting the line terminator to `\n`: the parser splits on `\n` / `\n\n`, never on `\r\n`, so the CRLF inside the value is preserved into the H2 frame. The agent's constraint is that no value contains the terminator.
_Avoid_: separator, delimiter, line separator, framing byte

## WebSockets

**Live WebSocket**:
A currently open WebSocket connection tracked by this MCP session — either `proxied` (relayed through odda's proxy from a Browser or the ambient `proxy_url` listener) or `direct` (opened by single-name `request_send` receiving a `101` WebSocket upgrade). Addressed by its handshake Flow's `flow_id`, discoverable via `ws_list`, and targeted by `ws_send` and `ws_close` (as distinct from historical WebSocket Flows in `flows.jsonl`, which may already be closed or from an earlier session). Lives until the peer closes it, `ws_close` tears it down, or the MCP session exits.
_Avoid_: active socket, open ws, ws session, ws handle

## Dialogs

**Dialog**:
A JavaScript modal (`alert`, `confirm`, `prompt`, `beforeunload`) that the page opens. Under odda, a dialog is a first-class open state of its tab: it stays open (never auto-accepted, never auto-dismissed) and it gates the tab — tab-touching tools reject until it is handled. The action that opened it returns with the dialog's details instead of hanging.
_Avoid_: dialog interceptor, notification, popup

**Dialog note**:
The dialog details a tool result carries when its own action opened the dialog (the trigger rule): `{dialog: {tab_id, type, message, default_value}}` in place of the normal result — plus `closed_dialog: {type, message}` on a `tabs_close` that closed a dialog tab. Read-only observation — it never handles the dialog.
_Avoid_: dialog response, modal state, dialog hint

**Dialog handling**:
Resolving an open dialog via the `dialog_handle` tool (`accept`/`dismiss`, `prompt_text` for prompts). The only way an agent changes a dialog's outcome; handling resumes the tab's frozen page JS, completes parked actions, and unblocks same-tab tools. A human closing the dialog in a headed window resolves it just as well: the tab unblocks (odda detects the close via a parked liveness probe and clears its dialog state), and a subsequent `dialog_handle` reports the dialog as already closed rather than double-handling it.
_Avoid_: dialog response, auto-accept, dialog handler

## Origin TLS

**Origin handshake**:
The TLS handshake odda performs with an upstream origin — the handshake the origin can fingerprint, as distinct from the browser-facing handshake.
_Avoid_: real browser TLS, browser TLS, TLS fingerprint

**Browser-facing handshake**:
The TLS handshake Chrome performs with odda's proxy, secured by the generated proxy certificate.
_Avoid_: client TLS, browser TLS

**ClientHello profile**:
The recorded Chrome client identity — cipher suites, extension set and values, supported groups, signature algorithms — that odda presents in every origin handshake.
_Avoid_: TLS fingerprint, JA3 profile, Chrome profile, browser profile

**Chrome-shaped origin handshake**:
An origin handshake synthesized from the ClientHello profile rather than from Go's TLS defaults.
_Avoid_: browser emulation, TLS spoofing, real browser TLS

## Proxy interception

**Proxy-script**:
A JavaScript file whose optional top-level hook functions (`request`, `response`, `websocket_message`) odda calls on every exchange passing the shared proxy chain. Installed via the `proxy_script_install` tool (`force` overwrites by name), persisted under `.odda/proxy-scripts/<name>/script.js`, re-added on session boot; scope is global (one chain shared across all browsers, not per-browser like userscripts). A hook sees the exchange as it was captured, never the proxy credentials; a throwing hook is logged and the exchange passes unmodified.
_Avoid_: addon, interceptor, proxy addon, mitmproxy script, userscript, middleware

## Passive scanning

**Scanner**:
The session-live passive analyzer of captured traffic: starts with each MCP session and observes Flows as that session writes them, recording Findings. Two definitional invariants: zero egress (nothing is ever sent — analysis of what was captured, only) and forward-only (a Flow that predates the Scanner's start is never analyzed; each Flow is observed exactly once, by the session that wrote it).
_Avoid_: watcher, monitor, audit module, linter

**Finding**:
The record of one Rule matching a Flow: a severity-tagged observation carrying the Flow's `flow_id`, `host`, and `path` alongside aggregated evidence and references. Findings accumulate append-only like Flows — an observation is never retracted; removing a Rule stops future Findings without erasing past ones. Response-body-only Findings (`response_body`, `response_dom`, `response_json` from declarative matchers or facet-pure `scan()` overrides) deduplicate per `(rule_id, host, body_sha256)` within a Ruleset epoch; header, request, mixed-evidence, and impure `scan()` Findings emit per Flow. See ADR-0065.
_Avoid_: alert, issue, hit, match

**Rule**:
A single passive check over one Flow's captured material, gated on flow context (scheme, status, content type, attribution). Rule identifiers are permanent — they key Findings — and unique across both scopes. No Rules ship with odda: the Scanner boots with an empty ruleset, and every Rule lives in a Rule slot surviving sessions.
_Avoid_: check, signature, template, detector

**Rule slot**:
One persisted unit of Rules: a named directory holding a single JavaScript file whose top-level `RULES` list defines the slot's Rules (dataset assets may sit beside it), living in one Scope — the Project rules dir or the Global rules dir, both managed by `rule_install` (`force` overwrites by name) and `rule_remove`. Re-loaded on every session boot; a slot that fails to load is skipped without blocking the others.
_Avoid_: rule file, custom rule, rule package

**Scope**:
Which of a Rule slot's two homes a rule belongs to: project or global. Every `rule_list` row carries it; `rule_install` and `rule_remove` take a `scope` selecting the home — project (the default) or global.
_Avoid_: rules location, rule origin, rule source

**Project rules dir**:
The directory project Rule slots persist in: `rules/` under the Data dir, created lazily on the first `rule_install`. Per-project, like the Proxy-scripts tree, and what `rule_install`/`rule_remove` manage.
_Avoid_: local rules dir, .odda rules

**Global rules dir**:
The directory global Rule slots persist in: `rules/` under the odda config home (`~/.config/odda` by default; the `ODDA_CONFIG_HOME` environment variable redirects it, and the Base profile lives under the same root). Machine-global — its slots load in every project and MCP session on the machine — and managed by `rule_install`/`rule_remove` with `scope: "global"`, or by hand.
_Avoid_: rules folder, user rules dir, rule store

**Disable**:
Project-scoped disabling of an installed Rule — a whole Rule slot by name, or a single Rule by id (`rule_disable`, undone by `rule_enable` with the same target). The Rule stays installed and listed, stops matching Flows arriving after the Disable, and the entry persists in the Data dir; the Global rules dir is never touched. `rule_list` names the entry holding each disabled Rule down, and `rule_enable` with the other key is refused with that name.
_Avoid_: mute, suppress, shadow, override

**Ruleset epoch**:
One immutable generation of the Scanner's live ruleset: the rules plus their compiled matchers, built at boot and rebuilt on every slot install, remove, force-swap, disable, or enable. Each Flow carries the epoch it arrived under, so mid-session ruleset changes never apply retroactively.
_Avoid_: ruleset version, rule generation, database generation, engine epoch

**Body memoization**:
The per-epoch cache of a Ruleset epoch's response-body scan results: keyed by (epoch, digest of the stored body bytes), holding every Rule's pre-gate body-stage evidence — dataset-backed `scan()` results included — under a byte-budget LRU with a hard entry cap. Gates and non-body evidence assembly stay per Flow (they filter after the cache), response-body-only Finding emission deduplicates per `(rule_id, host, body_sha256)` within the epoch (ADR-0065), and each epoch owns its cache and dedupe set — a ruleset mutation starts the next generation with empty ones — so a Rule installed after a body was seen still matches that body's later re-arrival.
_Avoid_: body cache, deduplication, result cache

## Parameter guessing

**FAS**:
The name of odda's parameter-guessing half. Never expanded — it is not an acronym.
_Avoid_: any expansion of "fas", param miner

**Harvest**:
The passive extraction of reusable material from Flows as the session writes them — Candidates, Words, Links — that feeds guessing. Zero-egress and forward-only like the Scanner; its output is a corpus, not Findings.
_Avoid_: watcher, tailer, extractor, scanner

**Store**:
FAS's persisted output under `fas/` in the Data dir: harvested Words, Candidates and Links, and Guess-run records, as append-only greppable files. Never written into odda's own Flow files.
_Avoid_: database, cache, fas index

**Word**:
Any token harvested from captured traffic; the raw material of guessing.
_Avoid_: term, string, token

**Candidate**:
A parameter name believed worth guessing — from structural harvest (JSON keys, form names, query keys in links), from the host's own Words, or from a Wordlist.
_Avoid_: potential parameter, guess name

**Wordlist**:
A file of parameter names. FAS bundles the core lists (param-miner's, Apache-2.0, attributed); anything heavier stays out of the repo and is referenced by path on a guess run.
_Avoid_: dictionary, bundled list

**Link**:
Any URL or path reference found in captured content.
_Avoid_: endpoint, hidden path, route

**Guess run**:
One execution of the guess tool against one captured Flow. Its sends bypass odda's capture proxy (dialing direct, or through the configured `upstream` when set) and are recorded in the Store, never as Flows.
_Avoid_: attack, scan, brute force

**Canary**:
The random value a guess run injects under every candidate name.
_Avoid_: payload, marker, seed value

**Cache-buster**:
The fresh random query parameter every replay carries, so no probe lands on a warm cache entry.
_Avoid_: nonce, buster param

**Junk control**:
A leaf-permuted control name (same prefix and bracket structure with a random suffix) used alongside varied-length baselines to verify that a candidate causes a reproducible change in invariant response attributes or keyword counts, rather than echo, query reordering, or body drift.
_Avoid_: fail attack, control request

## Agent-facing docs

**Skill**:
The single progressive-disclosure documentation bundle odda serves to agents over MCP (`skill://odda/SKILL.md`), routing to on-demand reference files (`config.md`, `userscript.md`, `proxy-script.md`, `rule.md`). The only prose docs surface: it carries what no tool surface can (schemas, API references, worked examples), and tool descriptions point directly to their relevant sub-file rather than repeating it.
_Avoid_: doc resource, guide resource, documentation, tutorial

## Testing

**Test module**:
A Go test file under `tests/e2e/` (one per former scrut document) that exercises a slice of odda's tool surface. Each test enters its own MCP session with its own data dir, so no state crosses test boundaries.
_Avoid_: test file, test script, test document

**Per-test session**:
An MCP session entered inside a single test's body (an in-process MCP client over the server), owning one Chrome, one proxy, and one tmp data dir. Torn down at the test's end. No session state crosses test boundaries.
_Avoid_: shared session, module fixture, per-doc server

**Fixture server**:
A local server bound to `127.0.0.1` on an auto-picked port, started by a test to provide a URL for browser navigation or proxy capture. Variants: a static file server, the dyn server, and raw-socket script servers. Torn down at the test's end.
_Avoid_: mock server, test server, httpd

**Dyn server**:
A local HTTPS server bound to `127.0.0.1` on an auto-picked port, started by the test suite as an in-process server to provide an HTTP/1.1 and HTTP/2 target with TLS and dynamic responses (`?body=&status=&header=&gzip=1`), with a self-signed cert generated at launch. Serves the same dynamic-response contract as the remote `xs2.top` testing server, but with no external network dependency.
_Avoid_: mock server, H2 server, xs2 server, dynamic fixture