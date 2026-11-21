# odda-fas

A Go MCP tool that works cooperatively with odda: it watches captured traffic,
harvests vocabulary and links from it, and guesses hidden parameters on
request.

## Language

**FAS**:
The name of this tool. Never expanded — it is not an acronym.
_Avoid_: any expansion of "fas"

**Flow**:
One captured HTTP exchange as odda records it (one line in `flows.jsonl`, one
read-only dir under `flows/`). Odda's term, used unchanged; FAS reads Flows and
never writes them.
_Avoid_: transaction, capture entry

**Store**:
FAS's own persisted output under `.odda/fas/` inside odda's data dir —
harvested vocabulary, links, and guess-run records as append-only greppable
files. Never written into odda's own files.
_Avoid_: database, cache

**Watcher**:
The background ingestion that processes each Flow as it lands, without any
agent action. FAS's passive half. Forward-only from its own start: Flows that
land while no FAS session is live are never harvested, and a body already
harvested for its host is not re-harvested within the session.
_Avoid_: extractor, tailer, scanner (odda's scanner is odda's)

**Link**:
Any URL or path reference found in captured content.
_Avoid_: endpoint, hidden path, route

**Secret**:
A credential-like value found in captured content, recorded with a kind and
severity.
_Avoid_: leak, sensitive data

**Word**:
Any token harvested from captured traffic; the raw material of guessing.
_Avoid_: term, string

**Wordlist**:
A file of parameter names. FAS bundles the core lists (param-miner's,
Apache-2.0, attributed); anything heavier stays out of the repo and is
referenced by path on a guess run.
_Avoid_: dictionary, bundled list

**Candidate**:
A parameter name believed worth guessing — from structural harvest (JSON keys,
form names, query keys in links), from Words, or from a Wordlist.
_Avoid_: potential parameter

**Guess run**:
One execution of the guess tool against one captured Flow.
_Avoid_: attack, scan

**Canary**:
The random value a guess run injects under every candidate name.
_Avoid_: payload, marker

**Cache-buster**:
The fresh random query parameter every replay carries, so no probe lands on a
warm cache entry.
_Avoid_: nonce, buster param

**Junk control**:
The same-shape random name sent alongside a candidate bucket; a response that
differs from its junk control beyond masking both sides' injected names is
the discovery signal, and echo alone is not (ADR-0007).
_Avoid_: fail attack, control request
