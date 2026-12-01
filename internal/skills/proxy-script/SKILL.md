---
name: proxy-script
description: Authors odda proxy-scripts — JavaScript hooks (request, response, websocket_message) that run on every exchange passing the shared proxy. Use when writing or installing a proxy-script (proxy_script_install, proxy_script_list, proxy_script_remove) to rewrite headers, bodies, or responses in flight.
---

# Proxy-scripts

A proxy-script is a JS file with optional top-level hook functions. odda calls
them for every exchange through the proxy, for every browser. Installs are
global: `proxy_script_install` with `source` or `file`, `name` the key,
`force` to overwrite; `proxy_script_list`, `proxy_script_remove` manage them.
They reload on session boot.

## Hooks

```js
function request(flow) { /* before the request goes upstream */ }
function response(flow) { /* before the response reaches the browser */ }
function websocket_message(flow, message) { /* message: { from, opcode, content } */ }
```

## The flow object

- `flow.request`, `flow.response`: `method`, `url` (`{ scheme, host, port,
  path, query }`), `httpVersion`, `statusCode`, `headers` (`get`, `getAll`,
  `set`, `add`, `remove` — ordered, duplicates kept), `body` (bytes), `text`
  (decoded; assigning re-encodes).
- `flow.metadata`: free-form object, yours.
- `flow.clientAddr`, `flow.serverAddr`, `flow.browserId` (read-only).
- `flow.respond(status, headers, body)`: answer the client without going
  upstream.
- `flow.error`

`Proxy-Authorization` never appears in a flow. Files under `.odda/flows/`
always hold the exchange as captured, before your hooks ran.

## Host API

- `log.info(...)`, `log.warn(...)`, `log.error(...)`
- `fs.read(path)` returns the file's text.

## Rules

- A throwing hook is logged and the exchange passes unmodified.
- Every hook call must finish within 5 seconds.
- No network or timers: hooks are synchronous.

## Example

```js
function request(flow) {
  if (flow.request.url.host.endsWith("example.com")) {
    flow.request.headers.set("X-Debug", "1");
  }
}
function response(flow) {
  if (flow.response.headers.get("content-type").startsWith("text/html")) {
    flow.response.headers.add("X-Touched", "yes");
  }
}
```
