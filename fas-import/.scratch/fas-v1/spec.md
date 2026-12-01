# fas-v1: passive harvest + link extraction + param guessing

Status: ready-for-agent

## Context

odda (Python MCP tool, `~/projects/odda`) captures every HTTP exchange under
`.odda/`: one JSON line per Flow in `flows/flows.jsonl`, a read-only dir
`flows/<id>/` holding `request`, `response_headers`, `response_body.<ext>`,
`meta.json`, bodies deduped into `objects/<sha256>`. fas is a separate Go MCP
server, spawned by the same harness in the same project cwd, that reads Flows
and guesses hidden parameters. It never writes odda's files.

See GLOSSARY.md for terms (Flow, Store, Watcher, Link, Word, Candidate,
Secret, Wordlist, Guess run). ADRs 0001-0004 record the hard decisions.

## Scope

### Watcher (passive half)

- Starts with the MCP session, stops with it. Forward-only from its own
  start: the baseline is the index size at watcher start; Flows landing while
  no fas session lives are never harvested (ADR-0003).
- Single-ingester per data dir: flock on `.odda/fas/.lock`; a session that
  cannot take the lock defers ingestion (retry every 30s) while still serving
  `guess`.
- Polls `flows/flows.jsonl` every 500ms for appended complete lines. Skips
  records with `error` set or `ws: true` (no stored body).
- Per Flow, ingests into the Store:
  - **Words** — tokens from request and response text: `[a-zA-Z0-9_-]+` and
    `[a-zA-Z0-9]+` splits, min length 3.
  - **Candidates** — JSON keys (nested as `parent[child]`), HTML
    input/textarea/select/button `name` attrs, query keys in `a[href]`,
    observed request query keys, urlencoded body keys, cookie names.
  - **Links** — from every stored response body.
  - **Secrets** — jsluice matchers on JS; curated regex set on all text
    bodies, with kind + severity.
- JS bodies (by content-type, plus inline `<script>` in HTML) go through
  jsluice `GetURLs` + `GetSecrets`; all text bodies (including JS) also get
  the regex pass; HTML bodies get goquery for forms/links.

### Store

- `.odda/fas/`: `links.jsonl`, `words.jsonl`, `candidates.jsonl`,
  `secrets.jsonl`, `runs.jsonl`. Append-only, greppable, one JSON line per
  value.
- Session boot loads existing values into in-memory sets; only values not
  already in a file are appended. Line shapes:
  - links/words/candidates: `{"value": ..., "host": ..., "first_seen_flow": ...}`
  - secrets: `{"kind": ..., "value": ..., "severity": ..., "host": ..., "first_seen_flow": ...}`
  - runs: run manifest + discovered params (see guess).

### guess (active half, the only MCP tool)

Input: `flow_id`, `where` (`url|body|cookies|headers`), opts:
`wordlists` (file paths), `insecure`, `proxy` (outbound proxy URL, default
direct), `delay_ms`, `max_candidates`.

- Candidate pool: bundled lists (`wordlists/` in repo: param-miner's
  `params` for url/body/cookies, `headers` for headers minus `boring_headers`,
  `wafparams` always included) + Store candidates for the flow's host +
  every referenced Wordlist file. Deduped, `max_candidates` caps it.
- Engine: bucket injection (start 1024 names per request; on 4xx/413/431 or
  transport error halve the bucket, min 1), response fingerprint = status +
  body sha256 + content-length, two baselines, a bucket whose fingerprint
  matches no baseline is interesting → binary-search halves until a single
  name is isolated → solo re-send confirms against a fresh baseline.
- Canary: per-run random 7-char lowercase value for injected names. Dynamic
  cache-buster query param (`fas_<rand>`) on every sent request.
- Replay: captured protocol (h1 as h1, h2 as h2, no down-conversion); TLS
  verify default, `insecure` opt-in. On h2, header-case probing is
  protocol-impossible (lowercase mandated) — documented, not worked around.
- Sends dial direct (ADR-0001). Requests sequential, `delay_ms` between.
- Output: MCP result `{run_id, requests_sent, discovered: [...]}` and a run
  manifest line in `runs.jsonl`: run settings, counts, duration, and per
  discovered param `{name, where, evidence: {status, request_line, body_excerpt}}`.
  No full traffic dump.

## Non-goals

Cache-poison validation, unkeyed-param/fat-GET/normalised scans, Rails
cloaking, SSRF/Lenscrack, port-DoS, crawling, timing oracle, fuzz-detect,
Burp/ZAP/HAR/waymore inputs, headless DOM.

## Test seams

1. **flowstore reader** — index parsing + flow-dir/body access against fixture
   `.odda` trees. Catches schema drift; misses odda-side regressions.
2. **harvest engines** — words/candidates/links/secrets from fixture bodies
   (HTML, JSON, JS). Catches extraction regressions; misses live-content
   weirdness.
3. **jsluice wrapper** — JS fixture → URLs + secrets. Catches wiring; misses
   tree-sitter internals.
4. **Store** — append-once semantics across reload.
5. **Watcher** — appended lines get ingested; baseline skips pre-existing
   lines; lock defers a second ingester.
6. **Replay client** — httptest targets: cache-buster present, h1/h2
   transport selection, insecure toggle.
7. **Guess engine** — httptest target that reacts to exactly one param name:
   bucket → binary search → solo confirm discovers it, nothing else.
