# odda

`odda` is a toolkit for agent-driven web security research, composable from a single MCP server. It gives an AI agent a real Chrome it can drive and observe, a transparent proxy that writes every flow to disk, a passive scanner, a hidden-parameter guesser, and a raw-HTTP send path for smuggling and race conditions.

- **Drive Chrome** — open, navigate, run JS, screenshot (optionally annotated with numbered markers + a ref/box legend), and interact with the page by accessibility-tree refs.
- **Capture every flow** — a transparent proxy writes every request/response to disk, including media bodies browser capture drops.
- **Scan as you capture** — every flow is passively scanned as it lands; findings append to a greppable index. Zero egress, forward-only.
- **Guess hidden parameters** — the same traffic feeds a harvested candidate pool; `fas_guess` replays a captured flow with buckets of names and bisects to the one that changes the response.
- **Observe JS in progress** — wrap functions/properties, plant source logpoints, record block coverage.
- **Craft raw HTTP** — byte-faithful sends for smuggling, parser-differentials, and races.

## Requirements

- No Node.js install needed — odda uses `node` from `PATH` when it is 20 or later and otherwise fetches a pinned Node.js (24.21.0, checksum-verified, about 30 MB) from nodejs.org on first start. `ODDA_NODE=/path/to/node` picks a binary, `NODE_MIRROR=https://…` redirects the download.
- Chrome or Chromium installed and on `PATH`
- TigerVNC's `Xvnc` (Debian/Ubuntu: `apt install tigervnc-standalone-server`) — every browser runs headed on its own virtual display; the noVNC client is built in
- Linux (amd64 or arm64)

## Installation

Download the `odda` binary for your platform from [GitHub Releases](https://github.com/ounissi-zakaria/odda/releases) and put it on `PATH`, or build from source (needs a C toolchain for tree-sitter):

```bash
go install github.com/ounissi-zakaria/odda/cmd/odda@latest
```

This installs the `odda` command (an MCP server plus one helper subcommand, with `--version` for the version probe). Then register the server with your harness — one MCP config entry, and every odda capability becomes typed tools your agent can call.

### Harness configuration

All configs spawn the same stdio server: `odda mcp`. One MCP process = one odda session with its own Chrome, proxy, and `.odda/` data dir (created lazily under the process's working directory on first use).

**Claude Code** — project `.mcp.json` (or `~/.claude.json` under `mcpServers`):

```json
{
  "mcpServers": {
    "odda": {
      "command": "odda",
      "args": ["mcp"]
    }
  }
}
```

**OpenCode** — `~/.config/opencode/opencode.json`:

```json
{
  "mcp": {
    "odda": {
      "type": "local",
      "command": ["odda", "mcp"]
    }
  }
}
```

**pi** — install the MCP adapter once (`pi install npm:pi-mcp-adapter`), then add to project `.mcp.json` (same `mcpServers` shape as Claude Code):

```json
{
  "mcpServers": {
    "odda": {
      "command": "odda",
      "args": ["mcp"]
    }
  }
}
```

### Chrome profile (one-time)

To give odda's isolated browser sessions a base profile (cookies, extensions, preferences):

```bash
odda init-chrome-profile
```

This opens a visible Chrome window pointed at odda's base profile directory. Log in, install extensions, and set preferences as you want them; close the window when done. odda copies this profile into each isolated browser session opened by `browser_open`. Skip this step to start from a clean profile each time.

### Configuration

Sessions take settings from two TOML files — project overrides global (strict replace per key, except `append_ignore_hosts` which appends to the inherited `ignore_hosts` list):

1. **Global** — `~/.config/odda/config.toml` (`ODDA_CONFIG_HOME` redirects the whole config home)
2. **Project** — `.odda/config.toml` under the MCP process's working directory

TOML files are read at session boot and can be reloaded live via `config_reload` (`config_get` reads the live in-memory configuration without touching disk); an unknown key or invalid value fails boot (or fails `config_reload` atomically) with the file and key named.

| Key | Default | Meaning |
|---|---|---|
| `max_browsers` | `3` | Most browsers open at once in the session (`0` = unlimited); over the limit, `browser_open` errors until one is closed |
| `stale_browser_timeout` | `0` (off) | Seconds without a tool call targeting a browser before odda auto-closes it — closed records stay reopenable, and read-only calls (`browser_list`, unfiltered `tabs_list`) don't count as targeting |
| `vnc_bind` | `127.0.0.1` | IP address the per-browser noVNC endpoints bind (raw VNC ports stay loopback-only) |
| `insecure` | `false` | Skip TLS certificate verification on origin and HTTPS upstream handshakes, and default `request_send` / `fas_guess` to insecure (overridable per call) |
| `upstream` | `""` (direct) | Chained upstream proxy URL (`http://`, `https://`, `socks5://`, or `socks5h://`, with optional `user:pass@`; SOCKS5 requires an explicit port and resolves DNS remotely) used by the proxy, `fas_guess`, and `request_send`; empty restores direct egress; credentials are redacted in `config_get` / `config_reload` |
| `ignore_hosts` | `[]` | Exact hosts (`data.winudf.com`) or leading subdomain wildcards (`*.gvt1.com`, subdomains only) passed straight through the proxy without MITM, capture, proxy-scripts, scanner, or FAS (strict replace across levels) |
| `append_ignore_hosts` | _(none)_ | Same syntax as `ignore_hosts`, but appends to the inherited list (deduplicated) without replacing global entries |

Example `config.toml`:

```toml
max_browsers = 5
stale_browser_timeout = 1800
vnc_bind = "127.0.0.1"
insecure = false
upstream = ""
ignore_hosts = ["*.gvt1.com", "optimizationguide-pa.googleapis.com"]
```

## Usage

Agents drive odda through the MCP tools (`browser_open`, `navigate`, `page_snapshot`, `request_send`, ...). Tab ids are integers, monotonic within a browser, and never reused; every browser/tab tool takes explicit `browser_id` / `tab_id` parameters.

A typical session:

```
browser_open          → {browser_id, tab_id}
navigate              → tab loads https://target.example/
read .odda/flows/flows.jsonl     → every request/response captured on disk
read .odda/scanner/findings.jsonl → what the scanner flagged in that traffic
read .odda/fas/candidates.jsonl   → parameter names harvested from that traffic
request_clone + request_send           → the Burp Repeater loop, as tools
```

All captured traffic is stored under `.odda/flows/<id>/` — request bytes, response body, headers, timing — plus the append-only `flows.jsonl` index. Identical response bodies are stored once under `.odda/objects/` and hard-linked into each flow. Grep the index to find flows; read `.odda/flows/<id>/response_body.*` for the body (including image/video/audio/font Content-Types that browser capture drops).

Reference guides for configuration, userscripts, proxy-scripts, and rules are served as a single progressive-disclosure MCP skill (`skill://odda/SKILL.md` routing to `skill://odda/config.md`, `skill://odda/userscript.md`, `skill://odda/proxy-script.md`, and `skill://odda/rule.md`), read with `resources/read`.

## Features

### Drive Chrome

A real Chrome (patchright over an embedded Node driver), always headed, each on its own odda-owned virtual display — so a browser never pops on your desktop, and you can watch or drive any of them yourself:

- **Open / navigate / eval / wait-for / screenshot** — drive the browser and run JS in the page.
- **Ref-driven page interaction** — `page_snapshot` returns the accessibility tree with `[ref=eN]` tags; pass the ref to `page_click` / `page_fill` / `page_hover` / `page_upload`. `page_snapshot` caps render depth — when the tree actually reaches the cap, cut points carry their hidden subtree depth (`[deeper=k]`) and the result ends with a note stating the real depth; `page_find` regex-searches the snapshot and returns matches with context instead of the whole tree (the cheap way to locate a ref on a large page); `diff: true` returns only the `-`/`+` lines that changed since the tab's previous same-depth snapshot (fresh refs on `+` lines are directly actionable; scrolling never reads as change; navigation clears the baseline); `boxes: true` adds element geometry for coordinate clicks. `page_click` and `page_hover` also accept viewport coordinates as a raw trusted event for targets the a11y tree can't name. `screenshot(annotate=true)` draws a numbered marker on every ref's box and returns a CSV legend mapping each number to its ref and viewport box — pixels, refs, and coordinates in one artifact for coordinate targeting (canvas, overlays, anything the a11y tree can't name). Cross-iframe is transparent.
- **Per-browser userscripts** — JS that auto-runs at `document_start` on every navigation, before the page's own scripts.
- **Dialog blocking** — `alert` / `confirm` / `prompt` / `beforeunload` stay open until handled: the action that opens one returns its details, other tools on that tab wait, and every same-browser result lists open dialogs. Resolve with `dialog_handle` (accept/dismiss, prompt text); a human closing it in a headed window works too.
- **Virtual displays (VNC + noVNC)** — `browser_open` / `browser_list` report `vnc_url` (native client, loopback) and `novnc_url` (open in any browser — the client is built in). One display per browser: the endpoint you connect to *is* the browser, which is how you find the one the agent means when it asks for help with a captcha or login. Endpoints bind localhost by default; `vnc_bind` in `config.toml` (reloaded via `config_reload`) exposes the noVNC endpoint on another interface (trusted-network posture: no auth — everything that can reach it can drive the browsers; remote boxes: SSH-tunnel). Raw VNC ports stay loopback-only.

### Capture every flow

A transparent proxy of odda's own sits between Chrome and the network; driving the browser *is* traffic capture. Every request/response is saved under `.odda/flows/<id>/`; the index is `.odda/flows/flows.jsonl`. The proxy verifies origin and HTTPS upstream TLS certificates by default (`insecure` in `config.toml` opts out), can chain through an upstream forward proxy (`upstream` in `config.toml`) to change the session's network vantage, and supports proxy-scripts (`proxy_script_install`: JavaScript `request` / `response` / `websocket_message` hooks) that rewrite traffic in flight while captured files keep what was actually exchanged.

### Scan as you capture

Every flow is passively scanned the moment it lands — driving traffic *is* scanning, and no scan step or trigger exists. Findings append to `.odda/scanner/findings.jsonl`, the same greppable-index habit as `flows.jsonl`: each line is one finding with `rule_id`, `flow_id`, `severity`, `title`, `evidence` (where in the flow each match sits, with the matched text), and `refs` (CWE/CVE/OSV identifiers). There is one line per rule–flow pair — repeated matches aggregate into that line's evidence — and the index is append-only: findings are never retracted, and removing a rule (`rule_remove`) stops its future findings only.

The scanner is passive by construction: **zero egress** (nothing is ever sent — analysis reads captured material only), **session-live** (only flows the current session captures are scanned), and **forward-only** (flows predating the session are never analyzed — no catch-up or backfill exists). No rules ship active: the scanner boots with an empty ruleset, and a fresh install scans nothing until rules arrive. Every rule is a JavaScript rule slot (`rule.js`, see `skill://odda/rule.md`) in one of two scopes, both reloaded on boot: this project's rules dir (`.odda/rules/`, where `rule_install` places slots and `rule_remove` / `rule_disable` / `rule_enable` retire, disable, and restore them — per-project like the rest of `.odda/`), and the global rules dir under the odda config home (`~/.config/odda/rules/` unless `ODDA_CONFIG_HOME` redirects it — managed by the same tools with `scope: "global"`, shared across every project on the machine). `rule_list` shows every rule with its scope. Rules match with regexes and structurally — tree-sitter queries over JavaScript, CSS selectors over HTML, paths over JSON. Installable slot sources for the converted high-signal corpus live under `tests/e2e/fixtures/rules/` — stack traces, leaked private/AWS/frontend keys, subdomain-takeover confirmations, compromised-CDN script imports, outdated-library detection via the offline retire.js dataset (which rides inside its slot), exposed metrics, and request-side token leaks (browser-driven flows only).

### Guess hidden parameters

As flows land, odda harvests the target's own vocabulary — JSON keys, form and link parameter names, words from responses — into `.odda/fas/` (`words.jsonl`, `candidates.jsonl`, `links.jsonl`). `fas_guess` replays a captured flow with buckets of candidate names (harvested keys and words first, then bundled wordlists and any `wordlists` you pass), compares each response against baselines and a junk control, and bisects any difference down to the single responsible name. It bypasses odda's capture proxy (using the session's `upstream` when configured, otherwise dialing direct) and records nothing as a flow — its audit trail is `.odda/fas/runs.jsonl`.

### Observe JS in progress

Three lenses, chosen by what you know, plus script discovery (`scripts_list`, `script_search`):

- **Wrap** — wrap a named function, constructor, or property (`wrap_calls_add`, `wrap_access_add`); attaches live to open tabs and runs from `document_start` on future navigations. Records `this`, `args`, `ret` (including Promise settlement), `op` (`get`/`set`), `ts`, and `stack`.
- **Logpoint** — plant a non-pausing observation at a source `url` + 0-based `line` + `col` (findable via `script_search`); evaluates `expr` in frame scope with optional `when` filter and `include_stack`.
- **Coverage** — record which code blocks execute across navigations (`coverage_start`, `coverage_snapshot`, `coverage_stop`); filters out browser/extension noise by default, supports `delta`, `only_executed`, `url_filter`, `summary`, and `with_lines` (0-based line/col + snippets).

Wrap and Logpoint dumps scope to the current page load by default (`all_navigations: true` includes pre-redirect records; `summary`, `tail`, `limit`, and `offset` bound large traces).

### Craft raw HTTP

Byte-faithful raw HTTP sends, bypassing the browser — the Burp Repeater model, as tools:

- **Wire-verbatim HTTP/1.1** — the request file *is* the wire; nothing is re-framed.
- **HTTP/2 frame-source** — the request file is parsed into H2 frames; a custom line terminator lets a literal CRLF live inside an H2 pseudo-header for downgrade smuggling.
- **Clone or craft** — `request_clone` copies a captured flow's exact bytes; `request_new` starts an empty file.
- **Multi-name pipeline** — pass several names to send several requests on one connection (H1 keep-alive, or H2 concurrent stream-multiplex) for same-connection attacks.
- **Concurrent send** — `repeat` fires N copies of one request concurrently for race conditions and limit-overrun attacks.
- **`fix_content_length`** — recompute Content-Length after body edits.

## How it works

- `odda mcp` is the only odda process you run: a stdio MCP server that owns the proxy, the browser manager, the scanner, and the flow storage. Your harness spawns it per agent session; closing the session tears everything down. It spawns one Node driver process for the browser side and, per open browser, a Chrome and its virtual display.
- The remaining CLI surface is helpers, not the automation surface: `odda init-chrome-profile` (interactive, human-run) and `odda --version`/`-V`.
- Project state lives in `.odda/` under the MCP process's working directory: `flows/`, `objects/`, `requests/`, `browsers/`, `rules/`, `proxy-scripts/`, `scanner/`, `fas/`. It's created lazily on the first state-producing call, not when the server boots.
- Errors from tools are odda's messages verbatim (as tool errors); unanticipated crashes log to the server's stderr, which the harness captures.
