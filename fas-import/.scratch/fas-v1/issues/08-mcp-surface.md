# MCP surface

Status: resolved

## Target

`main.go` — stdio MCP server, official `modelcontextprotocol/go-sdk`.

## Change

- One tool `guess(flow_id, where, opts)` wired to the guess engine.
- Watcher started at server boot, stopped at shutdown.
- Store dir under the resolved `.odda/fas/`.

## Acceptance

`go build` produces the binary; tool schema validates; end-to-end guess over an
httptest target via the tool handler works.
