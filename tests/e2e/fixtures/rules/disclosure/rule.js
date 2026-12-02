// See ADR-0035.
const _STACK_TRACE_PATTERNS = [
    String.raw`Traceback \(most recent call last\):`,
    String.raw`^\s*at [\w$.]+\(\w+\.java:\d+\)`,
    String.raw`^Fatal error: Uncaught`,
    String.raw`^#\d+ /\S+\(\d+\):`,
    String.raw`\(node:internal/[\w/]+:\d+:\d+\)`,
    String.raw`^\s*at (?:System|Microsoft)\.[\w.]+\(`,
];

const _PRIVATE_KEY_PATTERNS = [String.raw`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`];

const _SUCCESS_STATUSES = Array.from({ length: 100 }, (_, i) => 200 + i);
const _FRONTEND_CONTENT_TYPES = [
    "text/html",
    "text/javascript",
    "application/javascript",
    "application/x-javascript",
];
const _FRONTEND_SECRET_PATTERNS = [
    String.raw`["']?client_?[Ss]ecret["']?\s*[:=]\s*["'][^"'\n]{8,}["']`,
    String.raw`["']?api_?[Kk]ey["']?\s*[:=]\s*["'][^"'\n]{8,}["']`,
    String.raw`["']?refresh_?[Tt]oken["']?\s*[:=]\s*["'][^"'\n]{8,}["']`,
    String.raw`(?:console\.log|logger?\.\w+)\([^)\n]*password[^\n)]*`,
];

const _AWS_KEY_ID_PATTERN = String.raw`\bAKIA[0-9A-Z]{16}\b`;

const RULES = [
    {
        id: "disclosure.stack-trace",
        severity: Severity.HIGH,
        title: "Stack trace disclosed in a response body",
        body_patterns: _STACK_TRACE_PATTERNS,
        refs: ["CWE-209", "https://cwe.mitre.org/data/definitions/209.html"],
    },
    {
        id: "disclosure.private-key",
        severity: Severity.HIGH,
        title: "Private key disclosed in a response body",
        body_patterns: _PRIVATE_KEY_PATTERNS,
        refs: ["CWE-321", "https://cwe.mitre.org/data/definitions/321.html"],
    },
    {
        id: "disclosure.frontend-secret",
        severity: Severity.MEDIUM,
        title: "Hardcoded secret in a frontend script or page",
        body_patterns: _FRONTEND_SECRET_PATTERNS,
        statuses: _SUCCESS_STATUSES,
        content_types: _FRONTEND_CONTENT_TYPES,
        refs: ["CWE-798", "https://cwe.mitre.org/data/definitions/798.html"],
    },
    {
        id: "disclosure.aws-key",
        severity: Severity.HIGH,
        title: "AWS access key id disclosed in a response",
        body_patterns: [_AWS_KEY_ID_PATTERN],
        header_patterns: [_AWS_KEY_ID_PATTERN],
        refs: ["CWE-798", "https://cwe.mitre.org/data/definitions/798.html"],
    },
];
