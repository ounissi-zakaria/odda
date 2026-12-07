# Active WebSocket sending via request_send 101 upgrades and ws_send / ws_close / ws_list

ADR-0041 made WebSocket capture passive-only and deferred active sending to its
own ADR. Agents testing WebSocket endpoints need two capabilities: injecting
messages into an already-open proxied browser socket (reusing its live
authenticated session) and opening standalone/cloned WebSockets (handshake
tampering such as CSWSH/Origin, clean replay after the browser disconnects, or
fuzzing without fighting page reconnect loops).

## Decisions

**Reuse `request_send` on 101 upgrades — no `ws_open` tool.** `request_clone`
already clones captured 101 WebSocket Flows into `.odda/requests/<name>/`, and
HTTP/1.1 request files are wire-faithful. When a single-name `request_send`
receives `101 Switching Protocols` with `Upgrade: websocket`
(case-insensitive), odda records the handshake as a Flow (`"ws": true`,
`browser_id: null`), clears the handshake `timeout` read deadline, keeps the
connection alive as a `direct` Live WebSocket, pumps incoming frames into
`flows/<id>/ws.jsonl`, and returns the Flow record immediately. Direct sockets
inherit `request_send`'s direct dial, Chrome-shaped origin TLS (ADR-0060), and
`insecure` flag, are unaffected by `proxy_upstream_set` flips, and close and
seal `ws.jsonl` on MCP session exit. Non-WebSocket `101` responses (e.g.
`Upgrade: h2c`), multi-name `names` pipelines, and `repeat` sends never hold
sockets open — they treat `101` as a header-only response and close/continue
so smuggling probes and race sends neither hang nor leak sockets.

**Unified `flow_id` across `proxied` and `direct` Live WebSockets.** Every open
WebSocket in the MCP session — whether relayed through odda's proxy (`proxied`)
or opened by single-name `request_send` (`direct`) — is registered under its
handshake's `flow_id` and streams to `flows/<id>/ws.jsonl`. Three small MCP
tools cover the active surface:
- `ws_list`: lists currently live sockets in this MCP session (`flow_id`,
  `url`, `kind`, `ws_file`, `opened_at`, etc.). Necessary because historical
  `flows.jsonl` entries — including unsealed sidecars left by crashed sessions
  (ADR-0041) — cannot distinguish what is live right now.
- `ws_send`: sends one client→server message on a live `flow_id`.
- `ws_close`: closes a live `flow_id` with optional `code` (default `1000`) and
  `reason` (default `""`); on a `proxied` socket it closes both origin and
  browser legs cleanly and seals `ws.jsonl`.

**Message-level, client→server, fire-and-forget `ws_send`.** Sending stays at
the RFC 6455 message layer on `coder/websocket` (`opcode`: `"text"` or
`"binary"`, default `"text"`; mutually exclusive `content` or `file`, matching
`eval`/`page_fill`). Inline binary `content` is latin-1-escaped so payloads
copy-pasted from `ws.jsonl` round-trip verbatim; `file` sends raw bytes.
`ws_send` is client→server only — server→client injection into a browser is
deferred to future mutable proxy-script hooks — and returns immediately with
`{flow_id, opcode, bytes, ws_file}` without blocking for replies, keeping
ADR-0041's boundary that agents read `ws.jsonl` directly rather than through an
MCP read tool.

**Sidecar provenance and proxy-script bypass.** Every message sent via
`ws_send` appends to `flows/<id>/ws.jsonl` with `"from": "client"` and
`"injected": true` (omitted on passive browser/server traffic) on both
`proxied` and `direct` sockets, so `ws.jsonl` remains the complete wire
transcript while letting an agent or operator immediately separate what the
agent sent from passive traffic without joining back to `flows.jsonl`. On
`proxied` sockets, `ws_send` bypasses installed `websocket_message`
proxy-script hooks.

## Considered Options

- **Dedicated `ws_open` tool**: Rejected as redundant with `request_clone` /
  `request_new` / `request_send`, which already handle raw wire-faithful H1
  handshakes, direct dialing, Chrome-shaped TLS, and Flow recording.
- **Raw RFC 6455 framing (FIN, RSV, masking, control frames)**: Rejected in
  favor of message-level `coder/websocket`; raw-frame attacks require a
  hand-rolled framer and can be a separate ADR if ever needed.
- **Blocking `wait` on `ws_send` or `ws_recv` tool**: Deferred to keep the
  surface minimal and consistent with ADR-0041; additive later if polling
  `ws.jsonl` proves noisy in practice.
- **Bidirectional (`to: "client"`) injection on `ws_send`**: Deferred in favor
  of keeping `ws_send` uniform across `proxied` and `direct` sockets and
  handling browser-facing tampering via proxy-scripts if needed later.
