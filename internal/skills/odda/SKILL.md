---
name: odda
description: Configures odda (config.toml and config_reload) and authors odda userscripts, proxy-scripts, and passive-scanner rules. Use when editing odda configuration (upstream proxy, TLS verification, ignore_hosts, append_ignore_hosts) or writing, installing, or debugging userscripts, proxy-scripts, or scanner rules.
---

# odda

Progressive-disclosure reference guides for configuring and extending odda. Read only the reference file needed for the current task (via `resources/read` on its `skill://odda/<file>` URI):

- **Configuration (`config.toml`, `config_get`, `config_reload`)**: See [config.md](config.md) (`skill://odda/config.md`) — two-level TOML keys (`upstream`, `insecure`, `ignore_hosts`, `append_ignore_hosts`, `max_browsers`, `stale_browser_timeout`, `vnc_bind`), live-reload behavior, and guardrails.
- **Userscripts (`userscript_install`)**: See [userscript.md](userscript.md) (`skill://odda/userscript.md`) — per-browser `document_start` main-world JavaScript helpers.
- **Proxy-scripts (`proxy_script_install`)**: See [proxy-script.md](proxy-script.md) (`skill://odda/proxy-script.md`) — global proxy JavaScript hooks (`request`, `response`, `websocket_message`).
- **Scanner rules (`rule_install`)**: See [rule.md](rule.md) (`skill://odda/rule.md`) — passive-scan `RULES` declarations, matchers (regex, AST, DOM, JSON), gates, and `scan()` overrides.
