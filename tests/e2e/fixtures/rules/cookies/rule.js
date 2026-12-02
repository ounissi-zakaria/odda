// See ADR-0035.
const RULES = [
    {
        id: "cookie.xdebug-session",
        severity: Severity.HIGH,
        title: "Xdebug debug session observed (RCE candidate)",
        header_patterns: [String.raw`(?i:^set-cookie:\s*xdebug_session=)`],
        request_query_patterns: [String.raw`(?i:^xdebug_session_start$)`],
        request_browser_only: true,
        refs: ["https://xdebug.org/docs/step_debug"],
    },
];
