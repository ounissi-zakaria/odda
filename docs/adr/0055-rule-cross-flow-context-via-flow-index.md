# Rule cross-flow context through an in-memory flow index

Scanner rules that need other flows (`cache.wcd-static-path-dynamic-body` pairs
a static-looking path with the dynamic page whose body it returned) used to read
`flows/flows.jsonl` and sibling body files from the data dir on every lead. The
Go port gives rules `view.find_flows({host, path?, status_code?})` instead: the
scanner keeps every captured flow's index record in memory, keyed by host and by
`host + path`, seeded once at boot from `flows.jsonl` and extended on every
observed flow. A scan that calls it is never memoized. Rules cannot read files
under the data dir at all.

## Considered Options

- **Rule-side memory** (a module-level map the rule fills from every scan, as
  `WcdCacheMixRule` does): no host code, but it only pairs with flows scanned
  earlier in the same slot runtime, so pre-session flows and anything before a
  reload are invisible, and the memo path has to be dodged by reading an
  unrelated member.
- **A raw file-read primitive scoped to the data dir**: faithful to the Python
  rule, but every lead re-parsed the whole index and read candidate bodies from
  disk, and it hands rules a filesystem surface the engine already has in
  memory.

## Consequences

- The index costs a few hundred bytes per flow (about the size of
  `flows.jsonl` itself; 5 000 flows ≈ 2 MB). It is uncapped by decision; a
  recent-window bound is the agreed follow-up if a data dir grows large enough
  to matter.
- Bodies recorded before ADR-0045 carry no `body_sha256`; the index hashes such
  a body once, on the first lookup that returns its record, so `find_flows`
  always returns a digest when a body is stored and nothing is hashed at boot.
- Byte-identical bodies are detected by equal digests rather than by reading
  both bodies; the lookup itself touches no file.
