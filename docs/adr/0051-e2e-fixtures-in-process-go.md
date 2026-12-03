# e2e fixture servers are in-process Go constructors

Supersedes ADR-0033 (the dyn server as an ASGI app under hypercorn); the
local-server decision of ADR-0008 stands. The e2e suite's fixture servers —
the dynamic HTTPS HTTP/1.1 + HTTP/2 server, the websocket echo servers, the
raw-HTTP/2 path and header servers, the forward proxy, the slow-load and
close-without-response servers — live in `internal/testfix` as Go constructors
that listen on an auto-picked loopback port inside the test process, with a
self-signed ECDSA certificate generated in memory. Rejected: keeping the
Python scripts (a Python toolchain and hypercorn in a Go repo's test path, a
process spawn per script) and `httptest`'s TLS server alone (it speaks
HTTP/2 through its own handler stack and cannot emit the non-conformant or
verbatim shapes odda's leniency tests need — those use a raw `http2.Framer`).
The wire format is Go's, not hypercorn's: a reason phrase on the status line,
canonical header case on HTTP/1.1, Go's `Date` and header order. The e2e
specs assert semantics, never those bytes. Browsers are still driven for
real on odda-owned virtual displays (ADR-0040) and the suite runs in the
Docker runner `AGENTS.md` documents, with host runs for debugging — only
the fixture side moved in-process.
