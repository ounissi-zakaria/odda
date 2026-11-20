# The Watcher is forward-only from its own start

The Watcher processes Flows from the moment its session starts and never
before: no history backfill, no catch-up across offline gaps. Flows landing
while no fas session is live are never harvested — accepted deliberately, with
the cost visible (holes in the Store are holes in the default Candidate pool,
since wordlists beyond the bundled core are operator-supplied). This matches
odda's own scanner semantics (odda ADR-0034: forward-only, per-session).

An flock on `.odda/fas/.lock` makes one session the ingester; others defer
(two live watchers would otherwise double-append every Flow). Considered:
checkpoint catch-up on session start — rejected by the operator in favor of
odda-scanner symmetry.
