# The proxy is hand-rolled: raw bytes through, capture before hooks

No mitmproxy exists for Go, and the Go MITM proxies that do (goproxy, martian,
gomitmproxy) stop at HTTP/1.1 or re-encode the messages they relay, which
breaks odda's capture contract: the request and response files are the bytes
the client and server exchanged, duplicates per line (ADR-0013), non-conformant
header values included (ADR-0012), HTTP/2 crossed to HTTP/1.1 and back without
reshaping. So odda owns its proxy: `net` listeners, a generated CA under the
config home for the TLS interception, `crypto/tls` and `x/net/http2`'s
low-level framer for the HTTP/2 legs, raw head bytes stored as received,
bodies streamed verbatim, WebSocket tunnels relayed frame by frame, and
upstream chaining that swaps at runtime and drains live connections
(ADR-0024). Every exchange is captured before any proxy-script hook runs
(ADR-0018's split: files hold the pristine exchange, hooks shape what goes
upstream or back to the client). The cost is owning the protocol edge cases a
mature proxy has already met — a GOAWAY or RST_STREAM in mid-stream, a client
that half-closes, a server that never answers — and the e2e suite pins the
ones odda cares about.
