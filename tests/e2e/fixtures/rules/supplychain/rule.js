// See ADR-0035.
const _MALICIOUS_CDN_DOMAINS = [
    "polyfill\\.io",
    "bootcdn\\.net",
    "bootcss\\.com",
    "staticfile\\.org",
    "staticfile\\.net",
    "uncdn\\.com",
];
const _DOMAIN_ALTERNATION = _MALICIOUS_CDN_DOMAINS.join("|");

const _SCRIPT_SRC_FROM_MALICIOUS_CDN = compile_pattern(
    String.raw`<script\b[^>]{0,300}\ssrc\s*=\s*["'][^"']*` +
        String.raw`(?<![\w-])(?:${_DOMAIN_ALTERNATION})(?![\w.-])[^"']*["']`,
    "i",
);

const RULES = [
    {
        id: "js.malicious-cdn-import",
        severity: Severity.HIGH,
        title: "Script imported from a compromised CDN (2024 supply-chain set)",
        body_patterns: [_SCRIPT_SRC_FROM_MALICIOUS_CDN],
        refs: [
            "CWE-494",
            "https://sansec.io/research/polyfill-supply-chain-attack",
        ],
    },
];
