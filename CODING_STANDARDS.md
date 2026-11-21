## Code is the only source of truth

Internal code carries no prose: no comments, no doc comments. Behavior
is stated by the code itself — names, types, structure — or by the ADR it
points to, never paraphrased beside it: a paraphrase drifts while the code
moves on, and the doc becomes the lie. The only comments allowed:

- a bare pointer, one line, never rationale in its own words:
  `// See ADR-0005.` / `// See GLOSSARY.md` / `// See odda's ADR-0034.`;
- Go directives, their same-line reason included (it is part of the
  directive): `//go:embed`, `//nolint:...`.

Doc comments exist only where an agent consumes them verbatim, and in Go
there are none: the MCP tool's contract is its description and jsonschema
tag strings in `cmd/odda-fas/main.go`, string literals, not comments.
Scope: all first-party Go under `cmd/` and `internal/`. Reviewers: flag
any comment that is neither a citation nor a directive — the fix is code
that says it, or an ADR it points to.

## Architecture: thin surface, deep library

`cmd/odda-fas/main.go` stays thin — MCP wiring, the tool's input schema,
process startup — and ports its arguments to `fas.GuessInput` verbatim.
All behavior lives in `internal/`: the Watcher, the harvest engines, the
Store, the flowstore reader, the replay client, the guess engine.

## Agent-facing surfaces are self-contained

The one tool description states the name-level contract and cites nothing
repo-internal; the reader is an agent with no repo access. Input
constraints live in the jsonschema tags; results teach their own shape —
the guess result is `{run_id, requests_sent, discovered, notes, cancelled}` and `runs.jsonl` carries the run manifest — and everything passive is greppable files under `.odda/fas/`, never tools (ADR-0002).
