# Scanner findings carry host and path, and response-body findings deduplicate per Ruleset epoch

Every line appended to `.odda/scanner/findings.jsonl` carries `host` and `path` copied from the Flow record (`flows.jsonl`), so consumers can triage or filter findings directly without joining against the flows index.

Response-body-only Findings — those on a Flow with a stored body digest (`body_sha256`), where every evidence entry targets `response_body`, `response_dom`, or `response_json`, and (for `scan()` overrides) the scan stayed facet-pure (`datasetPure`) — are emitted at most once per `(rule_id, host, body_sha256)` within one **Ruleset epoch**. Non-body and mixed-evidence Findings (any evidence on `response_headers`, `request_query`, or `request_headers`, or any impure `scan()` reading request or cross-flow state) stay per Flow.

Deduplication happens in arrival order at `commit()` time and records the key only after the `findings.jsonl` append succeeds, so the first arriving matching Flow deterministically owns the Finding and a transient write failure never suppresses a later retry. Scoping the seen set to the in-memory **Ruleset epoch** preserves ADR-0034's forward-only, zero-shared-state invariant: a new MCP session starts fresh, and installing, force-swapping, or re-enabling a Rule creates a new epoch whose empty seen set lets updated Rules fire on already-seen bodies.

## Considered Options

- **Cross-session deduplication seeded from existing `findings.jsonl` on boot**: rejected — requires a boot-time scan of history and introduces shared cross-session state, contradicting ADR-0034 and suppressing findings when a rule is updated between sessions.
- **Deduplicating all Findings by `(rule_id, host, body_sha256)` regardless of evidence surface**: rejected — suppresses distinct request-side or header-side findings (e.g., tokens in query strings or `Set-Cookie` headers) that happen to share an identical or empty response body.
- **Keeping per-Flow emission and pushing deduplication to consumers**: rejected — static JS bundles repeat on every page load and generated ~85% duplicate findings in real audits, inflating `findings.jsonl` ~10×.

## Consequences

- **Amends Finding and Body memoization in `CONTEXT.md`**: a matching Flow whose response body was already reported for `(rule_id, host, body_sha256)` in the same Ruleset epoch produces no second `findings.jsonl` line.
- **Gating still precedes emission**: a Flow gated out (e.g., wrong status or content type) never marks `(rule_id, host, body_sha256)` as emitted, so a later Flow carrying the same body that passes the Rule's gates still fires.
- **Host and session boundaries stay intact**: two distinct hosts serving the same bundle each emit once, and separate MCP sessions observe independently.
