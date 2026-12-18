# Four-level session configuration with live config tools and unified upstream

Partially superseded by ADR-0066 (`odda mcp` CLI flags are dropped and `ignore_hosts` is added) and ADR-0067 (`upstream` adds `socks5://` / `socks5h://` and `request_send` tunnels through `upstream`).

Session configuration — `max_browsers`, `stale_browser_timeout`, `vnc_bind`, `insecure`, and `upstream` — resolves across four levels: Config home `config.toml`, Data dir `config.toml`, `odda mcp` CLI flags (strict 1:1 parity), and ephemeral runtime overrides via `config_get` / `config_set`. Unknown keys or invalid values fail boot (from TOML/flags) or fail atomically (from `config_set`) with no partial changes applied; `config_set` never writes to disk and `config_get` never creates the Data dir.

Chained upstream proxy configuration moved out of dedicated `proxy_upstream_*` tools into the single `upstream` config key (`""` or JSON `null` in `config_set` for direct egress, or `http://` / `https://` URL with optional embedded `user[:pass]@` credentials, redacted via `url.URL.Redacted()` in `config_get` / `config_set`). Changing `upstream` or `insecure` at runtime retires affected pooled origin connections (closing idle ones immediately and retiring in-flight ones on completion) only when the effective value changes, so pooled browser connections pick up the new egress or trust setting on their next request without aborting in-flight requests or tearing down active WebSocket/upgrade tunnels. `fas_guess` inherits `upstream` (dropping its separate `proxy` parameter and omitting proxy URLs from `runs.jsonl`), while `request_send` stays direct to preserve its wire-faithful contract. Loopback keeps `--proxy-bypass-list=<-loopback>` unconditionally.

All five keys are live-mutable via `config_set` (`max_browsers` on next `browser_open`, `vnc_bind` on newly opened browsers, `stale_browser_timeout` via a dynamically rescheduled reaper, `insecure` and `upstream` on the proxy). `config_set`'s description carries an explicit operator-permission guardrail warning agents not to change `max_browsers`, `stale_browser_timeout`, or `vnc_bind` without explicit user permission.

Considered options:

- Keeping `proxy_upstream_set` / `proxy_upstream_clear` / `proxy_upstream_get` separate and non-persistent: rejected — unifying upstream into Session configuration lets operators set a global or per-project upstream in `config.toml` or CLI flags while shrinking the MCP tool surface.
- Splitting `upstream` and `upstream_auth` into two config keys: rejected — standard `http://user:pass@host:port` URLs are cleaner across TOML, flags, and `config_set`, with `url.URL.Redacted()` keeping passwords out of tool outputs.
- Blocking `max_browsers`, `stale_browser_timeout`, and `vnc_bind` from `config_set`: rejected — keeping all five keys uniform under one tool with an explicit permission warning avoids special-case config surfaces while discouraging unsolicited agent edits.
