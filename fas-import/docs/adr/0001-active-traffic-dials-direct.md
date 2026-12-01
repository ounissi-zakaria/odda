# Active traffic dials direct; odda's capture is never written

Guess-run requests dial the target host directly (h1 or h2 as captured), never
through odda's proxy, and fas never writes anything into odda's files — the
obvious integration (route through the proxy so attack traffic lands in
`flows.jsonl`) was rejected because guess traffic is overwhelmingly noise and
would pollute the operator's browsing record. The audit trail lives in fas's
own Store: compact run manifests plus discovery evidence in
`.odda/fas/runs.jsonl`.

Considered: routing through odda's proxy with its own auth username for
attribution. Rejected for noise; also possible per-call via the guess `proxy`
option when an operator wants it.
