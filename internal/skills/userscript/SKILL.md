---
name: userscript
description: Authors odda userscripts — JavaScript that auto-runs at document_start in the page's main world on every navigation of the browser it is installed on. Use when writing, installing, listing or removing a userscript (userscript_install, userscript_list, userscript_remove) to hook page globals, observe network or crypto calls, or prepare state that a later eval reads back.
---

# Userscripts

A userscript is one JavaScript file that odda injects into every page of one
browser at `document_start` — before any page script — in the main world (the
page's globals are yours to read and wrap), in every frame. It re-runs on
every navigation. Installs are per browser.

```
userscript_install  browser_id=<id>  name=<slot>  source=<js> | file=<path>
userscript_list     browser_id=<id>  -> [{name, size}]
userscript_remove   browser_id=<id>  name=<slot>   (stops on new navigations)
```

Slots live at `.odda/browsers/<browser id>/userscripts/<name>/script.js`.
Installing an existing name replaces it. odda concatenates all of a browser's
userscripts, in name order, into one content script (its own logpoint helpers
come first), so install or remove takes effect on the next navigation only —
pages that are already open keep running the old script. Reinstalling does
not reload a page.

## What a userscript can do

- Read and wrap page globals: `window.fetch`, `XMLHttpRequest`, `crypto`,
  anything — including members defined later (guard with
  `Object.defineProperty` getters).
- Store observations on `window` for a later `eval` call to collect.
- Throw freely: odda wraps each userscript in its own `try/catch` and logs
  failures as `console.error('[odda] userscript <name> failed:', e)`, so an
  error never breaks the page or the other userscripts.

## Rules

- Plain JavaScript body, not a function: there is no `// ==UserScript==`
  metadata and no `GM_*` API.
- No top-level `await` and no `import`: the script runs synchronously as one
  classic script.
- Do not expect the DOM to exist yet — only `document.documentElement` is
  guaranteed; add a `DOMContentLoaded` listener or poll for the rest.
- Keep state on `window.__odda_<name>` and guard re-entry
  (`if (!window[key]) { … }`) so a second injection does not double-wrap.
- Runs on every frame and every http(s) page the browser loads through the
  proxy, including third-party iframes: cheap code only.

## Example

```js
const key = "__odda_fetchlog";
if (!window[key]) {
  window[key] = [];
  const orig = window.fetch;
  window.fetch = function (...args) {
    window[key].push({ url: String(args[0]), ts: Date.now() });
    return orig.apply(this, args);
  };
}
```

Read it back with `eval` (`js: "JSON.stringify(window.__odda_fetchlog)"`).
