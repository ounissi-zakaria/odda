# Guess pairs every probe with a junk control

The guess engine sends each bucket (and each bisect half) twice: once with
the candidate names, once with same-shape junk names, and compares the two
bodies after masking each side's injected names (and cache-buster) to a
token. A name is only bisected and reported when its response differs from
its control beyond that substitution. Injection order is positional (query
pairs are appended, not re-encoded through `url.Values.Encode`, which sorts)
so an echoed query lands character-for-character at the same offset in both
responses.

Replays delete the captured `Accept-Encoding` header so the Go transport
negotiates gzip itself and decompresses transparently: the engine and its
evidence excerpts always see plain bytes. With the header preserved, a gzip
origin hides the reflection from masking entirely and the flood returns
through the compressed stream; found live on the same lab's HTTP/2 home
page after the httptest suite (plain bodies) passed.

Without the control, any target that reflects the query string makes every
candidate "interesting": the bisect descends to every name and the run
reports the whole pool. Found live on the PortSwigger "Web cache poisoning
via an unkeyed query parameter" lab: a 6528-name pool was heading for
~13k requests and an all-names result.

Masking is symmetric: the union of candidate and junk names is stripped from
both bodies before comparing. One-sided masking was tried and failed live —
every dictionary-word candidate that occurs naturally in the page ("page",
"time", "text", "list" on a blog) survives on the control side and floods
the run with 133 false discoveries in the first 120 seconds. Union masking
erases echo and natural occurrences on both sides; genuine processing still
differs because it emits content the control never had. The buster pair is
masked first: single-character candidates like `f`, `a`, `s`, `c` otherwise
rewrite the `fas_<hex>` buster before its own mask can find it, leaving
per-side remnants that flood the run.

Known blind spot, deliberate: an unkeyed-but-otherwise-inert input (the
`utm_content` of that lab) differs from junk only in cache-key behavior,
which a body-diff oracle cannot see. When every probe matches its control
the result carries a note saying reflected-only input was suppressed, not
that the target is clean.

The run manifest is now written in two phases: a `status:running` line in
`runs.jsonl` before the first probe, a completion line (status ok|cancelled,
notes, requests_sent) at the end, with `.odda/fas/progress.json` rewritten
every 25 requests. The MCP tool context is plumbed through
`Orchestrator.Guess` into the engine's send loop, so cancelling the tool
call stops the run within one request and lands a partial manifest.

Third flood family, found live on matalan.co.uk
`POST /api/commerce?operation=ClientInit`: every response embeds fresh
per-request state (a `basket.id` of `<uuid>:<epoch-ms>`, a per-request
`ray`, a rotating backend `server`), so a probe can never equal its control
no matter what is masked. The bisect descended to every name it touched;
the run was cancelled at 3663 requests with 928 discoveries of which 926
were noise. The two that were real (an honored `x-http-method-override`
and a `sec-websocket-version` that crashes the platform's 404 handler)
were real only because they flip the status code — the one response
property a per-request rewrite cannot fake.

The engine already pays for two baseline replays before the pool; they now
decide the comparison surface. Each baseline is masked for its own
cache-buster and the pair is compared: equal → full masked body-diff as
before; different → the run degrades to status-code-only comparison and
carries a note, in the same spirit as the suppressed-reflection note — a
degraded result is a statement about the target, not a clean bill of
health. When the two baselines return different status codes even the
degraded comparison is noise, and the note says that too. Body-level
differences on a rewriting flow remain a blind spot, kin to the unkeyed
`utm_content`.
