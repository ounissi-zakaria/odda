# Verify origin and upstream TLS certificates by default

Origin TLS handshakes (`internal/proxy/h1.go`, `internal/chrometls`) and HTTPS upstream proxy handshakes (`internal/proxy/upstream.go`) verify server certificates against the system trust store by default. The `insecure` Session configuration key (default `false`) opts out across the proxy and also sets the default for `request_send` and `fas_guess` when a call omits its per-call `insecure` parameter (explicit per-call `insecure` still overrides it).

Flipping `insecure` mid-session via `config_set` retires affected pooled TLS origin connections (closing idle ones immediately and retiring in-flight ones on completion) when the value actually changes, so warm pooled HTTP/2 or TLS origin connections established under `insecure = true` are never reused after returning to verified mode while in-flight requests, active WebSockets/tunnels, and unaffected plain-HTTP origins keep running.

Considered options:

- Always skipping upstream certificate validation (previous default): rejected — silent auto-trust hides MITM and misconfigured targets on normal engagements, while an explicit `insecure = true` in `.odda/config.toml`, `--insecure`, or `config_set` covers self-signed staging hosts and local test fixtures without silently relaxing trust globally.
- Per-host `insecure_hosts` allowlist: deferred — a single boolean stays simple across TOML, CLI flags, and `config_set`; a host list can be added later without breaking `insecure`.
