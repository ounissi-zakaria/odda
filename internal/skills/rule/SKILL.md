---
name: rule
description: Authors odda scanner rules — JavaScript rule files (RULES lists) with regex, AST, DOM, and JSON matchers that passively flag captured flows. Use when writing or installing a rule slot (rule_install, rule_list, rule_disable, rule_enable, rule_remove).
---

# Rules

A rule slot is a directory holding one `rule.js` whose top-level `RULES` list
defines the slot's rules, plus any dataset assets beside it. Install with
`rule_install` (`source` or `file`, `name` the key, `scope` `project` or
`global`). Rules only ever read captured flows: zero egress.

## Rule shape

```js
const RULES = [
  {
    id: "disclosure.private-key",
    severity: "high",
    title: "Private key material in response body",
    body: ["-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----"],
    contentTypes: ["application/json", "text/"],
    refs: ["https://example.com/advisory"],
  },
];
```

- `id`: permanent, unique across both scopes; it keys findings.
- `severity`: `info` | `low` | `medium` | `high` | `critical`.
- Gates: `schemes`, `statuses`, `contentTypes` (prefix match), `browserOnly`,
  `requestBrowserOnly`.
- Regex matchers: `body`, `headers`, `requestQuery`, `requestHeaders`.
- Structural matchers: `ast` (tree-sitter queries over JS bodies and inline
  `<script>`), `dom` (CSS selectors over HTML), `json` (paths over JSON).
- `scan(view, bodySpans)`: optional override returning findings; when present
  the declarative gates do not run.

The complete field reference, the `view` API, and worked examples live in
`REFERENCE.md` beside this file.
