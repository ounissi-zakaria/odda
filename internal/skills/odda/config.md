# Configuration

odda resolves its six configuration settings across two disk-backed TOML files in ascending precedence:

1. **Global**: `<config home>/config.toml` (`~/.config/odda/config.toml` unless `ODDA_CONFIG_HOME` redirects it) — shared across all projects on the machine.
2. **Project**: `.odda/config.toml` under the MCP process's working directory — project-scoped.

The exact resolved paths for the current session are reported in `config_reload`'s description.

```
config_get     -> {max_browsers, stale_browser_timeout, vnc_bind, insecure, upstream, ignore_hosts}
config_reload  -> same 6 settings + changed: [<key>, ...] (+ closed_connections / note when applicable)
```

- `config_get` is read-only and returns the live in-memory effective configuration (never reads disk, never creates `.odda/`, never retires connections).
- `config_reload` re-reads both files from disk (defaults -> global -> project) and applies changes live. Missing files or removed keys fall back to the lower level / defaults. Any read, TOML syntax, unknown-key, or value error fails **atomically** — live configuration and open connections remain untouched and the error is returned verbatim.

## Keys

| Key | Type | Default | Description |
| --- | --- | --- | --- |
| `insecure` | bool | `false` | Skip TLS certificate verification on origin and HTTPS upstream handshakes, and default `request_send` / `fas_guess` to insecure (overridable per call). |
| `upstream` | string | `""` | Chained upstream proxy URL (`http://`, `https://`, `socks5://`, or `socks5h://`, with optional `user[:pass]@`). Used by the proxy, `fas_guess`, and `request_send`. Empty string `""` restores direct egress. SOCKS5 requires an explicit `:port` (1–65535) and resolves DNS remotely at the proxy. Loopback targets are unreachable via a remote upstream. Passwords are redacted in `config_get` / `config_reload`. |
| `ignore_hosts` | string[] | `[]` | **Replaces** the inherited list of hosts passed through the proxy without MITM or capture (no flows, objects, proxy-scripts, scanner, or FAS; still uses `upstream` when configured; does not affect `request_send` or `fas_guess`). Each entry is a bare hostname/IP literal (`cdn.example.com`, `127.0.0.1`, `::1`) or a leading subdomain wildcard (`*.example.com`, matching subdomains only, never the apex). No schemes, ports, paths, brackets, or mid-string `*`. Normalized to lowercase and deduplicated. Setting `ignore_hosts = []` clears inherited entries. |
| `append_ignore_hosts` | string[] | _(none)_ | **Appends** entries (same syntax and validation as `ignore_hosts`) to the inherited `ignore_hosts` list without replacing global entries; normalized and deduplicated in encounter order. Accepted in both global and project `config.toml`. When both `ignore_hosts` and `append_ignore_hosts` appear in the same file, `ignore_hosts` replaces first and `append_ignore_hosts` appends to the result. Not emitted separately by `config_get` / `config_reload` (its effect appears in `ignore_hosts`). |
| `max_browsers` | int >= 0 | `3` | Maximum concurrently open browsers (`0` = unlimited). |
| `stale_browser_timeout` | int >= 0 | `0` | Seconds of inactivity before an open browser is auto-closed (`0` = disabled). |
| `vnc_bind` | string (IP) | `"127.0.0.1"` | Bind IP address literal for noVNC HTTP endpoints (raw VNC stays loopback-only). |

## Guardrails

- Edit only the **project** `.odda/config.toml`; never edit the global `config.toml` without explicit user permission.
- Do not change `max_browsers`, `stale_browser_timeout`, or `vnc_bind` without explicit user permission.

## Live-reload effects

- `upstream` / `insecure`: retires affected pooled origin connections (closes idle ones immediately, retires in-flight ones on completion) so subsequent requests pick up the new setting immediately while in-flight requests and active WebSocket/upgrade tunnels finish.
- `ignore_hosts` / `append_ignore_hosts`: applies to new connections and subsequent plain-HTTP requests; already-open tunnels and in-flight requests finish untouched.
- `vnc_bind`: applies to newly opened browsers; already-open virtual displays keep their existing endpoints.
- `max_browsers`: applies on the next `browser_open`.
- `stale_browser_timeout`: reschedules stale-close checks immediately.

## Example (`.odda/config.toml`)

```toml
insecure = true
upstream = "socks5://127.0.0.1:1080"
append_ignore_hosts = [
  "*.telemetry.example.com",
  "cdn.example.com",
]
```

Calling `config_reload` applies edits to `.odda/config.toml` and reports updated effective keys in `changed`.
