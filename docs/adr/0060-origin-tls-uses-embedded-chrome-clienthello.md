# Origin TLS uses an embedded Chrome ClientHello

The proxy terminates browser TLS (ADR-0059) and then opens its own TLS
connection to each origin. Go's `crypto/tls` sends a Go-only ClientHello,
which anti-bot stacks can use as a signal even when the browser is Chrome.
A real Chrome 158 ClientHello record was captured, including its GREASE,
ML-KEM key share, ALPS, GREASE ECH and `trust_anchors` extensions, and is
embedded as `internal/chrometls/profile.bin`.

Every origin-facing handshake parses that raw record with uTLS's
blunt-mimicry fingerprinter, patches SNI and ALPN for the target, shuffles
extensions the way Chrome does, and generates fresh key shares. The
browser-facing handshake stays `crypto/tls` with the odda CA; only the
origin-facing leg mimics Chrome. The proxy's HTTP/1.1, HTTP/2 and
WebSocket origins use the handshake, and so do `request_send` and FAS.
TLS to an HTTPS upstream proxy stays `crypto/tls`: the upstream proxy,
not an origin, sees it.

There is no `crypto/tls` fallback and no Chrome version negotiation: a
profile parse or handshake failure fails the connection. The profile is
static, so a Chrome update does not update it. The golden test emits a
ClientHello to a local server and compares its stable shape to the
embedded profile (cipher suites, groups, signature algorithms, extension
IDs, ALPS and `trust_anchors`; GREASE ECH is deliberately random). It
catches code regressions, not profile drift; recapture the profile
manually when the target's Chrome changes. uTLS is pinned at v1.8.2.
