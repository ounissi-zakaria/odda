---
name: proxy-script
description: Authors odda proxy-scripts — JavaScript hooks (request, response, websocket_message) that odda runs on every exchange passing the shared proxy, for every browser. Use when writing, installing, listing or removing a proxy-script (proxy_script_install, proxy_script_list, proxy_script_remove) to rewrite headers, bodies, URLs or responses in flight, answer requests locally, or observe WebSocket traffic.
---

# Proxy-scripts

A proxy-script is one JavaScript file. Its top level runs once when it is
installed (and again on every session boot); the hook functions it defines are
called for every exchange through the proxy, from every browser, in both
directions.

```
proxy_script_install  name=<slot>  source=<js> | file=<path>  [force=true]
proxy_script_list     -> [{name, size, ...}] from disk, annotated with live state
proxy_script_remove   name=<slot>   (live instance + on-disk source)
```

Slots live at `<data dir>/proxy-scripts/<name>/script.js`; a name that already
exists needs `force`. A script whose top level throws is rejected at install;
on boot it is skipped with a line in the server log.

## Hooks

```js
function request(flow) {}                       // before the request goes upstream
function response(flow) {}                      // before the response reaches the client
function websocket_message(flow, message) {}    // each relayed frame, both directions
```

Define only the hooks you need, as top-level functions with those exact names.
Scripts run in name order; each script sees the changes of the earlier ones.

- `flow.request` — `method` (read/write, uppercased), `url` (below),
  `httpVersion`, `headers` (below), `body` (`Uint8Array`, read/write), `text`
  (the body with `Content-Encoding` undone; read/write — assigning stores the
  string's UTF-8 bytes as is, it does not re-apply the encoding).
- `flow.response` — `null` inside `request`; otherwise `method`, `url`,
  `statusCode` (read/write), `reason` (read/write), `httpVersion`, `headers`,
  `body`, `text`.
- `url` = `{scheme, host, port, path, query}` on both messages (`flow.request.url`,
  `flow.response.url`). `scheme`, `host`, `port` (number) and `path` are
  read/write on the request (the `path` setter keeps the query; a leading `/` is
  added if missing); `query` reads as an object of strings (the first value per
  name) and accepts an object of strings, an object of arrays, or a plain string
  without `?`.
- `headers` — ordered, duplicates kept, names matched case-insensitively:
  `get(name)` → first value or `undefined`, `getAll(name)` → array, `has`,
  `set` (replaces every occurrence), `add` (appends), `remove` (every
  occurrence), `keys()` → names in wire order, `items()` → `[[name, value],
  …]` in wire order, `length`.
- Assigning `body` sets `Content-Length` and drops `Transfer-Encoding`.
- `flow.respond(status = 200, headers, body)` — answer the client yourself;
  the request never goes upstream. `headers` is an object (a value or an array
  of values per name) or an array of `[name, value]` pairs; `body` is a string
  or `Uint8Array`; `Content-Length` is set for you.
- `flow.error` — `null` or a string. Assigning it makes odda answer the client
  with an error flow and skips the origin.
- `flow.metadata` — an object that lives for the exchange: stash something in
  `request`, read it back in `response`.
- `flow.clientAddr`, `flow.serverAddr` (`null` until connected), `flow.browserId`
  (string or `null`), `flow.websocket` (boolean) — read-only.
- `message` (third hook only) — `{from: "client"|"server", type: "text"|
  "binary", content: Uint8Array, text: string|null, isText}`; read-only, the
  hook observes frames.

`Proxy-Authorization` never appears in a flow. The files under `.odda/flows/`
always hold the exchange as captured, before any hook ran.

## Host API

- `log.debug`, `log.info`, `log.warn`, `log.error` — arguments joined with
  spaces (objects as JSON) to the server's stderr, prefixed with the level and
  the script's name.
- `fs.read(path)` — the file's text (absolute path); throws on failure.

## Rules of the runtime

- The engine is goja: ES2015+ syntax (`let`/`const`, classes, arrow functions,
  template literals, destructuring, spread, `async`/`await`) and the standard
  builtins (`JSON`, `RegExp`, `Map`, `Set`, `Promise`, typed arrays). There is
  no `fetch`, no `XMLHttpRequest`, no timers, no `console`, no `require`, no
  `TextEncoder`/`atob`. Hooks are synchronous.
- A hook that throws is logged (level `error`, with the script's name) and the
  exchange continues unmodified: every change the hook made so far is rolled back.
- Each hook call and the top-level load must finish within 5 seconds; a slower
  hook is interrupted and treated as a throw.
- Hooks run on the proxy's hot path: no heavy work, no blocking.

## Example

```js
const TOKEN = fs.read("/home/me/token");

function request(flow) {
  if (flow.request.url.host.endsWith("example.com")) {
    flow.request.headers.set("X-Debug", "1");
    flow.metadata.seen = Date.now();
  }
}

function response(flow) {
  const ct = flow.response.headers.get("content-type") || "";
  if (ct.startsWith("application/json")) {
    flow.response.headers.add("X-Touched", "yes");
  }
}

function websocket_message(flow, message) {
  if (message.isText && message.text.includes("secret")) {
    log.warn("secret in frame from", message.from);
  }
}
```
