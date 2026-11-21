# odda-fas

`fas` is a Go MCP server that works cooperatively with
[odda](../odda): a Watcher passively harvests from every Flow odda
captures, and a single `guess` tool finds hidden parameters by replaying
a captured Flow with buckets of candidate names.

It is not an acronym.

## What it does

- **Passive (the Watcher)** — as Flows land in `.odda/flows/flows.jsonl`,
  fas harvests Words, Candidates (JSON keys, form names, link query
  keys, request params, cookies), Links (jsluice-parsed JS plus regex
  over HTML/JSON), and Secrets. Forward-only from its own start: Flows
  landing while no fas session lives are never harvested. A body
  byte-identical to one already harvested for its host skips the
  body-side engines; the request side still runs.
- **Active (the guess tool)** — one tool:
  `guess(flow_id, where: url|body|cookies|headers, …)`. Replays the Flow
  in its captured protocol (h1 as h1, h2 as h2), packs up to 1024
  candidates per request, and pairs every probe with a same-shape
  junk-name control: a name is only reported when its response differs
  from its control beyond masking both sides' injected names, so input
  that is merely reflected (query echo, natural occurrences in the page)
  is not reported. Sends dial direct — never through odda's proxy —
  and every request carries a fresh cache-buster; response bodies arrive
  decompressed. A run appends a `status:running` line to `runs.jsonl`,
  rewrites `progress.json` every 25 requests, and honors cancellation.
  On HTTP/2 Flows, header names are protocol-forced lowercase, so
  header-case probing is impossible there. The same pipeline runs
  without MCP: `odda-fas guess -flow <id> -where <where>` streams
  per-request progress to stderr and the result JSON to stdout.

There are deliberately no query tools: everything passive is a greppable
JSONL file under `.odda/fas/` — `links.jsonl`, `words.jsonl`,
`candidates.jsonl`, `secrets.jsonl`, `runs.jsonl`. See `GLOSSARY.md`
for the vocabulary and `docs/adr/` for the binding decisions.

## Installation

```bash
go build -o /usr/local/bin/odda-fas ./cmd/odda-fas
```

Building embeds tree-sitter via CGo (for jsluice), so a C compiler must
be present. Bundle your own extra wordlists anywhere on disk and pass
their paths via the guess tool's `wordlists` option; fas ships only
param-miner's core lists (Apache-2.0, attribution in
`internal/words/data/PARAM-MINER-LICENSE`).

### Harness configuration

Same pattern as odda: spawn `odda-fas` per agent session, from the
same project working directory as the odda session, so both resolve the
same `.odda/`.

```json
{
  "mcpServers": {
    "odda-fas": {
      "command": "odda-fas"
    }
  }
}
```

## Development

```bash
go test ./...   # full suite
go vet ./...
```

Spec and tickets for this build live in `.scratch/fas-v1/`.
