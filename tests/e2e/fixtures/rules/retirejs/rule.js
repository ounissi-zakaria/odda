// See ADR-0037.
const _DATASET_FILENAME = "jsrepository.json";

const _VERSION_GROUP = "version";

const _VERSION_CLASS = String.raw`[0-9][0-9.a-z_\\-]+`;

const _REQUEST_PATH = "request_path";
const _RESPONSE_BODY = "response_body";

const _JS_CONTENT_TYPES = [
    "text/javascript",
    "application/javascript",
    "application/x-javascript",
    "text/jscript",
];

const _SEVERITY_MAP = {
    low: Severity.LOW,
    medium: Severity.MEDIUM,
    high: Severity.HIGH,
    critical: Severity.CRITICAL,
};
const _SEVERITY_ORDER = [Severity.INFO, Severity.LOW, Severity.MEDIUM, Severity.HIGH, Severity.CRITICAL];

let _librariesCache = null;

class OutdatedLibraryRule {
    constructor(id, severity, title, refs) {
        this.id = id;
        this.severity = severity;
        this.title = title;
        this.refs = refs;
    }

    get body_corpus() {
        return _filecontentPlan()[0];
    }

    scan(view, bodySpans) {
        const mime = (view.content_type || "").split(";", 1)[0].trim().toLowerCase();
        if (!_JS_CONTENT_TYPES.some((prefix) => mime.startsWith(prefix))) return [];
        const body = view.body;
        const bodyBytes = view.body_bytes;
        if (body === null || bodyBytes === null) return [];
        const digest = sha1(bodyBytes);
        const [patterns, rows] = _filecontentPlan();
        const spans = bodySpans !== null && bodySpans !== undefined ? bodySpans : new Array(patterns.length).fill(null);
        const evidence = [];
        const refs = [];
        let worst = Severity.INFO;
        const path = String(view.record.path || "");
        for (const [library, row] of rows) {
            const routed = [];
            for (const i of row) routed.push([patterns[i], spans[i]]);
            const detected = _detect(library, routed, path, body, digest);
            if (detected === null) continue;
            const [version, extractor, offset] = detected;
            const where = extractor === "filename" ? _REQUEST_PATH : _RESPONSE_BODY;
            for (const advisory of library.advisories) {
                if (!_isVulnerable(version, advisory)) continue;
                evidence.push({where: where, offset: offset, detail: _detail(library.name, version, extractor, advisory)});
                for (const r of advisory.refs) if (!refs.includes(r)) refs.push(r);
                if (_SEVERITY_ORDER.indexOf(advisory.severity) > _SEVERITY_ORDER.indexOf(worst)) worst = advisory.severity;
            }
        }
        if (evidence.length === 0) return [];
        return [
            {
                rule_id: this.id,
                flow_id: String(view.record.id ?? "?"),
                severity: worst,
                title: this.title,
                evidence: evidence,
                refs: refs,
            },
        ];
    }
}

const RULE = new OutdatedLibraryRule(
    "js.outdated-library",
    Severity.HIGH,
    "Outdated JavaScript library with known vulnerabilities",
    ["https://github.com/RetireJS/retire.js"],
);

const RULES = [RULE];

function _detect(library, routed, path, body, digest) {
    const version = library.hashes[digest];
    if (version !== undefined && version !== null) return [version, "sha1", 0];
    for (const pattern of library.filename) {
        const match = pattern.search(path);
        if (match !== null) {
            const version = match.group(_VERSION_GROUP);
            if (version) return [version, "filename", match.index];
        }
    }
    for (const [pattern, spans] of routed) {
        const match = _filecontentMatch(pattern, spans, body);
        if (match !== null) {
            const version = match.group(_VERSION_GROUP);
            if (version) return [version, "filecontent", match.index];
        }
    }
    return null;
}

function _filecontentMatch(pattern, spans, body) {
    if (spans === null) {
        if (!passes_literal_gates(pattern, body)) return null;
        return pattern.search(body);
    }
    if (spans.length === 0) return null;
    return pattern.match(body, spans[0][0]);
}

function _detail(name, version, extractor, advisory) {
    const label =
        advisory.summary || advisory.refs.filter((r) => r.startsWith("CVE")).join(", ") || "unnamed advisory";
    const bounds =
        advisory.atOrAbove !== null ? `vulnerable ${advisory.atOrAbove} - ${advisory.below}` : `vulnerable below ${advisory.below}`;
    return `${name} ${version} (via ${extractor}) — ${advisory.severity}: ${label} (${bounds})`;
}

function _isVulnerable(version, advisory) {
    if (advisory.below !== null && _isAtOrAbove(version, advisory.below)) return false;
    return advisory.atOrAbove === null || _isAtOrAbove(version, advisory.atOrAbove);
}

function _isAtOrAbove(version, bound) {
    let left = version.split(/[.-]/).map(_comparable);
    let right = bound.split(/[.-]/).map(_comparable);
    const width = Math.max(left.length, right.length);
    while (left.length < width) left.push(0);
    while (right.length < width) right.push(0);
    for (let i = 0; i < width; i++) {
        const a = left[i];
        const b = right[i];
        const aIsNum = typeof a === "number";
        if (aIsNum !== (typeof b === "number")) return aIsNum;
        if (a > b) return true;
        if (a < b) return false;
    }
    return true;
}

function _comparable(component) {
    return /^[0-9]+$/.test(component) ? parseInt(component, 10) : component;
}

function _libraries() {
    if (_librariesCache === null) {
        const document = JSON.parse(read_dataset(_DATASET_FILENAME));
        _librariesCache = Object.keys(document).map((name) => _compileLibrary(name, document[name]));
    }
    return _librariesCache;
}

function _filecontentPlan() {
    const libraries = _libraries();
    const patterns = [];
    const rows = [];
    for (const library of libraries) {
        const start = patterns.length;
        for (const pattern of library.filecontent) patterns.push(pattern);
        const row = [];
        for (let i = start; i < patterns.length; i++) row.push(i);
        rows.push([library, row]);
    }
    return [patterns, rows];
}

function _compileLibrary(name, entry) {
    const extractors = entry.extractors || {};
    return {
        name: name,
        filename: _compilePatterns(extractors.filename || []),
        filecontent: _compilePatterns(extractors.filecontent || []),
        hashes: Object.assign(Object.create(null), extractors.hashes || {}),
        advisories: (entry.vulnerabilities || []).map(_compileAdvisory),
    };
}

function _compilePatterns(raws) {
    const compiled = [];
    for (const raw of raws) {
        try {
            const pattern = raw.replace("§§version§§", `(?P<${_VERSION_GROUP}>${_VERSION_CLASS})`);
            compiled.push(compile_pattern(pattern));
        } catch (err) {
            log.warn(`retire.js pattern for '${raw}' not compilable; skipped`);
        }
    }
    return compiled;
}

function _compileAdvisory(raw) {
    const identifiers = raw.identifiers || {};
    const cves = identifiers.CVE || [];
    return {
        below: raw.below ?? null,
        atOrAbove: raw.atOrAbove ?? null,
        severity: _SEVERITY_MAP[String(raw.severity)],
        summary: String(identifiers.summary ?? ""),
        refs: [...cves, ...(raw.info || [])],
    };
}
