// See ADR-0035.
const _SESSION_TOKEN_PARAM = [
    String.raw`(?i:^(?:sess\w*|phpsessid|jsessionid|asp\.net_sessionid` +
        String.raw`|token|access_token|auth_token|authtoken|id_token|auth)$)`,
];

const _PASSWORD_PARAM = [String.raw`(?i:^(?:pass|pwd|passwd|password\w*)$)`];

const RULES = [
    {
        id: "request.cleartext-authorization",
        severity: Severity.HIGH,
        title: "Authorization header sent over cleartext HTTP",
        request_header_patterns: [String.raw`(?i:^authorization:)`],
        schemes: ["http"],
        browser_only: true,
        refs: ["CWE-319", "https://cwe.mitre.org/data/definitions/319.html"],
    },
    {
        id: "request.session-token-in-url",
        severity: Severity.MEDIUM,
        title: "Session token passed in the URL query string",
        request_query_patterns: _SESSION_TOKEN_PARAM,
        browser_only: true,
        refs: ["CWE-598", "https://cwe.mitre.org/data/definitions/598.html"],
    },
    {
        id: "request.password-in-url",
        severity: Severity.MEDIUM,
        title: "Password passed in the URL query string",
        request_query_patterns: _PASSWORD_PARAM,
        browser_only: true,
        refs: ["CWE-598", "https://cwe.mitre.org/data/definitions/598.html"],
    },
];
