---
name: rule
description: Authors odda scanner rules — rule.js files whose RULES array declares passive-scan rules (regex matchers over request/response material, tree-sitter AST matchers over JavaScript, CSS-selector DOM matchers and JSON-path matchers, plus scan() overrides for dataset lookups) that run on every flow the session captures. Use when writing, installing, listing, disabling, enabling or removing rules (rule_install, rule_list, rule_disable, rule_enable, rule_remove).
---

# Scanner rules

Captured flows are passively scanned while the session lives: every flow the
session writes is checked against the installed rules, and matches append to
`.odda/scanner/findings.jsonl` — each line carries `rule_id`, `flow_id`,
`host`, `path`, `severity`, `title`, `evidence`, and `refs`, never retracted.
Response-body-only findings (`response_body`, `response_dom`, `response_json`
from declarative matchers or `scan()` overrides that only read the flow's
dataset facet) deduplicate per `(rule_id, host, body_sha256)` within the
current ruleset epoch (reset on rule install, remove, disable, enable, or a
new session); header, request, mixed-evidence, and `scan()` overrides reading
request material or `find_flows` emit per flow. Nothing is ever sent anywhere
(the scanner reads captured material only), and flows that predate the session
are never scanned.

## Installing rules

```
rule_install    name=<slot>  source=<js> | file=<path> [assets=[<dataset>, …]]  [scope=project|global] [force=true]
rule_list       -> [{slot, id, severity, scope, state, error, disabled_by}, …] one row per rule; a disabled rule carries disabled_by = {kind: name|id, value}: the entry holding it down
rule_disable    name=<slot> | id=<rule id>
rule_enable     name=<slot> | id=<rule id>     (strict: errors on a no-op, and on the other key when an entry holds the rule down — the error names that entry; rules still held down by their other entry are listed in still_disabled)
rule_remove     name=<slot>  [scope=…]
```

A slot is one directory holding one `rule.js` (and the datasets it reads).
The default scope is the project's rules dir (`.odda/rules/`); `scope:
"global"` installs under the odda config home and fires in every project on
the machine. Installing from a file path copies the datasets you name in
`assets` (paths relative to the rule file) into the slot — nothing else rides
along; a dataset the rule reads at load but that `assets` omits fails the
install. Install validates before persisting: a file that fails
to load, or whose rule ids collide with another slot in either scope, is
rejected naming the problem and nothing reaches disk.

Rules apply from arrival, not from scan time: a rule installed mid-session
matches flows captured after the install, never retroactively. Removing or
disabling a slot stops its future findings only. Disables are project state
(they persist under `.odda/`); removing a project slot takes its disable
entries with it, and `force` keeps a slot's name-keyed disable across the
swap.

## The rule file

`rule.js` evaluates as one JavaScript program (goja: ES2015+ syntax, standard
builtins, no `require`, no `fetch`, no timers). Its top level sets `RULES`,
an array of plain objects. The program runs under the same trust boundary as
proxy-scripts, so it can load datasets riding next to it.

Host globals, available at load time and inside `scan`:

- `Severity` — `INFO`, `LOW`, `MEDIUM`, `HIGH`, `CRITICAL`.
- `compile_pattern(src)` → `Pattern` — a host-flavoured regex (below), no
  default flags (use `(?m)` / `(?i)` inline).
- `passes_literal_gates(patternOrSource, text)` → boolean — the engine's
  cheap required-literal prefilter; use it before scanning in `scan`.
- `sha1(bytes)` / `sha256(bytes)` → lowercase hex; `b64decode(s)` → `Uint8Array` (strict
  alphabet, throws otherwise); `inflate(bytes)` → `Uint8Array` (zlib, gzip
  or raw deflate, auto-detected; throws on bad data).
- `unquote(s)` → percent-decoded string (invalid UTF-8 → U+FFFD, malformed
  `%` kept, `+` untouched); `escape_re(s)` → `s` with every character but
  `[A-Za-z0-9_]` escaped.
- `read_dataset(name)` → the UTF-8 text of `<slot dir>/<name>`; `name` is a
  relative path, anything escaping the slot throws; a missing file throws an
  `Error` with `name === "FileNotFoundError"`. Read datasets at the top
  level, once per load — never inside `scan`.
- `log.debug`, `log.info`, `log.warn`, `log.error` → the server's stderr.

```js
const RULES = [
  {
    id: "example.backup-artifact",
    severity: Severity.HIGH,            // or "high"
    title: "Database backup served from the web root",
    refs: ["CWE-200"],
    body_patterns: ["-- PostgreSQL database dump", "^INSERT INTO users \\(.*password"],
    content_types: ["application/", "text/"],
  },
];
```

## Fields — matchers and gates

A rule declares matchers (what to look for) and gates (which flows). Every
matcher that is set runs; each match becomes one evidence entry; a flow must
pass every gate that is set for any of the rule's matchers to apply.

Matchers over raw text — each pattern is a string:

- `body_patterns` — the stored response body. Evidence
  `{where: "response_body", offset: <code-point offset of the match>,
  detail: <matched text>}`.
- `header_patterns` — the stored raw response headers (status line + header
  lines, `"Name: value"`). `where: "response_headers"`, character offsets.
- `request_query_patterns` — the request URL's query parameter *names*; a
  matching parameter becomes `where: "request_query"`, the whole
  `name=value` pair as detail, the parameter's index as offset.
- `request_header_patterns` — the request's header lines `"Name: value"`.
  `where: "request_headers"`, the header's index as offset.

Structured matchers — each entry is an object, every key but the selector
optional:

- `ast: [{query, capture, pattern}]` — a tree-sitter query over JavaScript
  bodies (JS content types, or `text/plain` / `application/octet-stream` /
  none with a `.js` / `.mjs` / `.cjs` suffix) and over inline `<script>`
  bodies in HTML. Every capture of every match counts, unless `capture`
  names one capture to keep; `pattern` filters the captured text. Evidence
  `{where: "response_body", offset: <code-point offset of the capture in the
  body>, detail: <captured text>}`.
  A predicate (`#eq?`, `#match?`, …) must sit inside the root node's
  parentheses: `… (identifier) @fn (#eq? @fn "eval"))`. After the closing
  parenthesis it is silently ignored — `(call_expression function:
  (identifier) @fn) (#eq? @fn "eval")` matches every call. A pattern for a
  whole node takes an extra wrap: `((comment) @c (#match? @c "keep"))`.
- `dom: [{selector, attribute, pattern}]` — a CSS selector over HTML bodies
  only (`text/html`, `application/xhtml+xml`). `attribute` reads that
  attribute (the element is skipped when it is absent), else the trimmed
  element text; `pattern` filters it. Evidence
  `{where: "response_dom", offset: <index of the element in the selection>,
  detail: <attribute value or element text>}`.
- `json: [{path, pattern}]` — a path lookup over JSON bodies only
  (`application/json`, `text/json`, `*+json`). The path is
  `$.users[0].email` style: `.name` or `['name']` for object keys, `[3]`
  for an array index, `[*]` for every array item (or every key of an object,
  in sorted order); a missing step yields nothing. Only scalar leaves match
  (strings verbatim, numbers and booleans as text, `null` as `null`; objects
  and arrays read as the empty string). Evidence
  `{where: "response_json", offset: <index in the flattened result list>,
  detail: "<resolved path> = <value>"}`.

Gates — a flow must pass every gate that is set:

- `schemes` — request schemes only (`["http", "https"]`); empty matches all.
- `statuses` — response status codes only; error flows never pass a status
  gate.
- `content_types` — prefixes against the response Content-Type (parameters
  stripped, lowercased): `["text/"]` matches `text/html; charset=utf-8`.
- `browser_only` — only flows that rode a browser's proxy credentials;
  crafted `request_send` probes are invisible to these rules.
- `request_browser_only` — the browser gate scoped to the request-side
  matchers only.

`severity` and `title` ride onto every finding the rule records; `refs`
(CWE/CVE/OSV identifiers or URLs) ride along unchanged. All matches of all
matchers for one rule on one flow aggregate into one finding with one
evidence list; details are capped at 200 characters.

## Patterns are host-flavoured, not JS RegExp

Matcher strings and `compile_pattern` take Python/Perl-flavoured regex
strings compiled by the host: RE2 compiles what it can; regexp2 takes the
rest (backreferences, lookarounds, `{n,m}` with a large `m`, possessive or
atomic groups). `\Z` is end of text; `(?P<name>…)` and `(?P=name)` work.
Rule-field patterns compile with MULTILINE (`^`/`$` match at line breaks);
`compile_pattern` has no default flags. Shorthand classes (`\w`, `\d`, `\s`,
`\b`) are ASCII on the RE2 path and Unicode on the regexp2 path — spell out
a class when it matters.

`Pattern` — `source`, `group_names`, `search(text)` → `Match` or `null`,
`match(text, pos)` anchored at code-point `pos`, `find_all(text)` → `Match[]`.
`Match` — `index` (= start), `text` (group 0), `start()`, `end()`,
`span()` → `[start, end]`, `group(nameOrNumber)` → string or `null` for a
non-participating group.

Body patterns of the live ruleset compile into one multi-pattern engine —
one pass per body whatever the rule count. Shapes the engine cannot scan
exactly (backreferences, lookarounds, word boundaries) still ride that pass
as approximate prefilters confirmed only on candidate bodies; shapes that can
match the empty string, or bounded repeats over wide content (`.{50,300}`,
`[^\n]{0,8000}`), never reach the engine and scan behind their literal gates
instead. Findings are identical on every path; only the cost differs. Keep
patterns bounded and literal-anchored.

## Rule ids are permanent

Rule ids key the findings index — the pair (rule id, flow id) is a finding's
identity. Pick a dotted `<family>.<name>` id (like `example.backup-artifact`)
and never rename it once findings exist; ids must be unique across every
installed slot in both scopes.

## The severity scale

The triage order: `info` — noteworthy, nothing to act on; `low` — hygiene
debt, not exploitable on its own; `medium` — real exposure that needs triage;
`high` — likely-exploitable exposure; `critical` — drop-everything compromise
risk. Declarative rules carry one static severity; a `scan` override may
choose per finding.

## scan() overrides

When a check cannot be expressed as patterns and gates — dataset lookups,
version comparisons, cross-referencing request and response — give the rule
a `scan` method:

- `scan(view, bodySpans)` returning `null` lets the declarative matchers and
  gates run.
- Returning an array makes it authoritative: those findings are recorded
  verbatim (empty array = no findings) and the declared matchers and gates do
  **not** run — the override owns its own gating (check the content type
  yourself).
- Findings are plain objects with `{rule_id, flow_id, severity, title,
  evidence: [{where, offset, detail}], refs}` (the scanner fills `host` and
  `path` from the flow record when writing `findings.jsonl`).
- A rule that throws or runs longer than 5 seconds is skipped for that flow
  (logged); capture is unaffected. Still, check for the material you need.

### Declaring a body corpus

A dataset rule whose body check is "match these patterns" declares them
instead of scanning them itself: `body_corpus: [compile_pattern("…"), …]`.
The engine compiles them into the shared body-stage pass and hands their
spans to `scan` as `bodySpans`: one entry per pattern, aligned with
`body_corpus` — an array of `[start, end]` code-point spans, or `null` when
that pattern did not ride the engine pass (then scan it yourself behind
`passes_literal_gates`).

### FlowView — what a scan() can read

Each property is read from disk once, on first use. Reading material the flow
never stored throws an `Error` named `FileNotFoundError`.

- `record` — the flow's index record: `id`, `method`, `scheme`, `host`,
  `port`, `path`, `browser_id` (null for non-browser flows), `status_code`
  (null on error flows), `total_duration_ms`, `body_file` (relative stored-
  body path or null), `body_sha256` (hex or null), `error` (message or null),
  `ws`.
- `request` — the stored raw request (request line + headers + body).
- `request_method`, `request_path` (target with query) — string or null.
- `request_query`, `request_headers` — arrays of `[name, value]` pairs, in
  order.
- `response_headers` — the stored response headers (status line + headers).
- `body` — the stored response body, leniently decoded; `null` when absent.
- `body_bytes` — `Uint8Array` of the raw stored body (hash this, never the
  decoded text); `null` when absent.
- `content_type` — the response Content-Type value or `null`.
- `is_browser` — whether the flow rode a browser's proxy credentials.
- `find_flows({host, path?, status_code?})` — index records of the captured
  flows on `host` (every flow in this data dir, earlier sessions included),
  narrowed to an exact `path` and/or `status_code` when given. Each record has
  the same fields as `record`, and `body_sha256` is present whenever a body is
  stored: pair flows by digest — equal `body_sha256` means byte-identical
  bodies. This is cross-flow context, so a scan that calls it is never
  memoized; rules cannot read files under the data dir.
- `dataset_facet()` — array `[method, scheme, host, port, path, browser_id,
  status_code, error, body_file suffix, stored response headers or null]`.

Repeated bodies are memoized on (ruleset, body bytes, facet); a scan that
reads beyond the facet — request-side material or `find_flows` above all — is
never memoized, so a cached result can never answer for a flow it never saw.

## Worked example — dataset-backed scan()

A complete slot: the dataset installs alongside when `rule_install` gets the
file path with `assets=["fingerprints.json"]`.

```js
const REPO = JSON.parse(read_dataset("fingerprints.json"));
const ENTRIES = REPO.entries.map((item) => ({
  software: item.software,
  pattern: compile_pattern(item.pattern),   // each has a "version" group
  vulnerable_below: item.vulnerable_below,
  severity: item.severity,
  refs: item.refs || [],
}));

function versionTuple(version) {
  return version.split(".").map((part) => (/^\d+$/.test(part) ? Number(part) : 0));
}

function atLeast(version, floor) {
  const a = versionTuple(version), b = versionTuple(floor);
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const d = (a[i] || 0) - (b[i] || 0);
    if (d !== 0) return d > 0;
  }
  return true;
}

const RANK = { info: 0, low: 1, medium: 2, high: 3, critical: 4 };

RULES = [
  {
    id: "example.outdated-software",
    severity: Severity.HIGH,            // the listing default
    title: "Known-vulnerable software version served",
    scan(view) {
      const mime = (view.content_type || "").split(";")[0].trim().toLowerCase();
      if (!mime.startsWith("text/") || view.body === null) return [];
      const evidence = [], refs = [];
      let worst = "info";
      for (const entry of ENTRIES) {
        if (!passes_literal_gates(entry.pattern, view.body)) continue;
        const match = entry.pattern.search(view.body);
        if (match === null || atLeast(match.group("version"), entry.vulnerable_below)) continue;
        evidence.push({
          where: "response_body",
          offset: match.start(),
          detail: `${entry.software} ${match.group("version")} < ${entry.vulnerable_below}`.slice(0, 200),
        });
        for (const r of entry.refs) if (!refs.includes(r)) refs.push(r);
        if (RANK[entry.severity] > RANK[worst]) worst = entry.severity;
      }
      if (evidence.length === 0) return [];
      return [{ rule_id: this.id, flow_id: String(view.record.id), severity: worst,
                title: this.title, evidence, refs }];
    },
  },
];
```

## Worked example — AST and DOM matchers

```js
RULES = [
  {
    id: "example.eval",
    severity: Severity.MEDIUM,
    title: "eval() of dynamic input",
    refs: ["CWE-95"],
    ast: [{ query: "(call_expression function: (identifier) @fn arguments: (_) @args (#eq? @fn \"eval\"))", capture: "args" }],
  },
  {
    id: "example.inline-secrets",
    severity: Severity.HIGH,
    title: "Hard-coded API keys in inline scripts",
    ast: [{ query: "(pair key: (property_identifier) @key value: (string (string_fragment) @val) (#eq? @key \"api_key\"))", capture: "val" }],
    content_types: ["text/html"],
  },
  {
    id: "example.git-exposed",
    severity: Severity.MEDIUM,
    title: "Page references .git metadata",
    refs: ["CWE-538"],
    dom: [{ selector: "a[href*='.git/'], script[src*='.git/']" }],
  },
  {
    id: "example.user-email",
    severity: Severity.LOW,
    title: "User emails embedded in JSON",
    json: [{ path: "users[*].email", pattern: "@example\\.com\\Z" }],
  },
];
```
