---
name: userscript
description: Authors odda userscripts — JavaScript that auto-runs at document_start in the page's main world on every navigation of the browser it is installed on. Use when writing, installing, or debugging a userscript (userscript_install, userscript_list, userscript_remove).
---

# Userscripts

A userscript is a JS file that odda injects into every page of one browser at
`document_start`, before the page's own scripts, in the main world (the page's
globals are yours to read and wrap). It re-runs on every navigation. Installs
are per browser: `userscript_install` with `source` or `file`, `name` the key,
`userscript_list` to see them, `userscript_remove` to stop one.

## What a userscript can do

- Read and wrap page globals: `window.fetch`, `XMLHttpRequest`, `crypto`,
  anything defined later (guard with `Object.defineProperty` getters).
- Store observations on `window` for a later `eval` call to collect.
- Throw freely: odda wraps each userscript in `try/catch`, so an error never
  breaks the page.

## Rules

- No top-level `await`; the script runs synchronously at document_start.
- Do not touch the DOM expecting it to exist — only `document.documentElement`
  is guaranteed.
- Keep state on `window.__odda_<name>` so `eval` can find it.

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
