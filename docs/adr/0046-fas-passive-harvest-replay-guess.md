# odda's FAS is a session-long passive harvest that guesses through odda's own request sender

odda-fas started as a standalone project that tailed odda's flow store over
its own MCP tool and sent probes with its own HTTP client. Merged into odda
(ADR-0001 of odda-fas is superseded by this decision), it is one engine in the
one `odda mcp` process: the flow store's post-append observer enqueues every
captured record and a single drain goroutine harvests words, candidate
parameter names with their observed flag values, links and per-response JSON
key groups per host, skipping error and websocket records and reading each
body once per `(host, body sha256)`. Nothing is harvested on the proxy's
goroutines, so a slow harvest never delays a request; `fas_guess` drains the
pending queue synchronously before it starts, so a guess sees everything the
agent has already captured. Guesses replay the captured flow as raw bytes
through the request package's replay client, so the probe travels the same
wire path as `request_send`; its responses are recorded in the FAS store,
never as flows. The candidate pool follows Param Miner: the request's own
parameter names are blacklisted per surface (query and body keys for url and
body, cookie names for cookies, request header names for headers) so observed
parameters are never reported as hidden, flag-valued keys are probed with the
inverted observed value (`true`→`false`, `1`→`0`), structural candidates
(JSON, form, query, and saved candidates, kept whole up to 128 runes rather
than sliced mid-bracket) and explicit user wordlists precede harvested flat
words (filtered to header names only — excluding status lines and header
values — with pure-digit tokens and words over 32 runes dropped, and no hard
per-host cap), and wordlist entries are used verbatim. Response comparison
follows Param Miner's invariant-attribute and keyword-count fingerprinting
(structural counts plus case-insensitive, JSON-unescaped counts of the canary
and error/structure keywords) rather than whole-body hashing: baselines probe
varied random name lengths (`1`, `4`, `6`, `9`, `16`, plus a 2-param baseline)
and intersect invariants so reflected URLs and ticking timestamps drop noisy
attributes automatically; differing chunks are confirmed against leaf-permuted
controls (`permute`, preserving prefix and bracket structure) with adaptive
baseline fold-in on failed replication; single-candidate leaves must pass
multi-round alternating verification before reporting. The
harvest stores flat candidates under `<data dir>/fas/` (`words.jsonl`,
`candidates.jsonl`, `links.jsonl`, `runs.jsonl`, `progress.json`) and keeps
JSON key groups in memory for the session only, because they are ranking
input, not findings. Links are extracted from HTML by attribute selectors and
from JavaScript by the AST package through one seam (`fas.SetJSLinks`), so the
engine never depends on a particular parser. The trade-off is durability: a
session that ends mid-harvest loses nothing already appended, but the in-
memory JSON groups and any queued records are gone; we accept that because a
guess is always an interactive act within one session.
