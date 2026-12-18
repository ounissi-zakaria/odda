# Proxy passthrough via `ignore_hosts` and three-level Session configuration

Partially supersedes ADR-0063; partially superseded by ADR-0068 (ephemeral `config_set` is replaced by two-level disk-backed `Configuration`, `config_reload`, and `append_ignore_hosts`). Session configuration drops `odda mcp` CLI flags and resolves across three levels — Config home `config.toml`, Data dir `config.toml`, and ephemeral runtime overrides via `config_get` / `config_set` — with strict replace at every level. `odda mcp` takes no configuration flags.

Adds `ignore_hosts` (`[]string`, default `[]`) to Session configuration. Each entry is a host-only, case-insensitive pattern: either an exact hostname/IP literal (`data.winudf.com`, `127.0.0.1`, `::1`) or a leading subdomain wildcard (`*.gvt1.com`, matching subdomains only and never the `gvt1.com` apex). Entries are normalized to lowercase and deduplicated in encounter order; empty strings, whitespace, schemes (`://`), paths (`/`), ports (`host:port`, `[ipv6]:port`), bare `*`, `*.`, mid-string `*`, and empty labels are rejected. In `config_set`, `ignore_hosts` is a non-nullable JSON array (`omitted` leaves it unchanged, `[]` clears it, `null` is rejected by schema) and is agent-mutable without an operator-permission guardrail (like `insecure` and `upstream`).

When a proxied connection targets an ignored host (from a browser or `proxy_url`):

- **HTTPS `CONNECT`**: matches the `CONNECT` host first, and for IP-literal `CONNECT` also matches the peeked TLS ClientHello SNI. On match, odda splices raw TCP bytes bidirectionally (replaying any peeked ClientHello bytes and still dialing through `upstream` when configured) — zero MITM, zero body buffering, no Flow/Object/error-Flow, no proxy scripts, no scanner, no FAS. Failed dials still return `502 Bad Gateway` to the client without recording an error Flow.
- **Plain HTTP**: forwards through the existing HTTP forwarder (honoring `upstream` and keep-alive) while skipping Flow capture (including error Flows) and proxy scripts.
- **Runtime updates**: changing `ignore_hosts` via `config_set` applies to new connections (and subsequent requests on plain-HTTP keep-alive); existing MITM tunnels and in-flight requests finish untouched, and `config_set` returns a note stating this.
- **Direct tools**: `request_send` and `fas_guess` bypass the proxy (ADR-0063) and are unaffected by `ignore_hosts`.

Considered options:

- **Observer-only skip (Scanner + FAS only) or MITM without capture**: rejected — still MITMs and buffers large out-of-scope downloads (e.g. Chrome component models, APK mirrors) in proxy RAM and/or `.odda/objects/`.
- **Union merging across TOML layers**: rejected — keeping strict replace across all three levels preserves uniform Session configuration rules across every key.
- **Built-in Chrome-noise defaults**: rejected — defaulting to `[]` preserves odda's capture-everything-unless-configured invariant; operators place machine-wide ignores in Config home `config.toml`.
- **Keeping `odda mcp` CLI flags (1:1 parity under ADR-0063)**: rejected — `odda mcp` is spawned by harnesses rather than interactively, and CLI flags add redundant parsing and awkward list encodings without meaningful value over `config.toml` and `config_set`.
