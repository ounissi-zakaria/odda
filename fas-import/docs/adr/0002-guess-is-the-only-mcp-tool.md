# guess is the only MCP tool; the Store files are the interface

The MCP surface is exactly one tool: `guess`. Everything passive is exposed as
greppable JSONL files under `.odda/fas/` instead of query tools, mirroring
odda's own design (`findings.jsonl` has no query tool either; ADR-0043 there
blesses reading the data dir directly). The guess tool consumes the Store
internally for per-host Candidates, so nothing is lost by not exposing it.

Considered: `extract` and `list_*` query tools. Rejected: an agent-invoked
extract tool isn't passive by definition, and query tools duplicate what
file-reading already does for this ecosystem's agents.
