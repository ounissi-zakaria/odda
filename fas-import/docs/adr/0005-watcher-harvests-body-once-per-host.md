# The Watcher harvests a byte-identical body once per host per session

The Watcher skips a Flow's body-side harvest when the same
(host, body_sha256) pair was already harvested this session. This is
output-neutral by construction — every body-side append dedupes on
(value, host), so identical bytes can never add a Store line — while
skipping the expensive engines (jsluice/tree-sitter on JS and
inline-script HTML) on the most repetitive traffic: re-fetched bundles
and polling responses. The request side always runs, since repeat visits
carry different requests (new cookies, query keys); the key includes
the host, so identical bytes on a second host still harvest; and the pair
is marked seen only after a body was actually read, so a missing body
file never poisons the set. Considered: persisting the seen set across
sessions — rejected, forward-only (ADR-0003) already accepts per-session
cost; skipping the whole Flow — rejected, it would lose request-side
Candidates.
