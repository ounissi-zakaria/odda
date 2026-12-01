# Replay client

Status: resolved

## Target

`internal/guess/replay.go` — same-protocol request sender.

## Change

- Parse raw request bytes from the Flow dir; rebuild as an outbound request.
- h1 flows: force HTTP/1.1 (NextProtos http/1.1); h2 flows: force h2.
- Dynamic cache-buster query param on every send; per-run canary value.
- TLS verify default, insecure opt-in; optional outbound proxy.

## Acceptance

httptest h1 target sees the cache-buster param; transport selection honors the
captured protocol; insecure toggle affects TLS config.
