# Guess engine

Status: resolved

## Target

`internal/guess` — bucket injection, binary search, response diffing,
orchestration.

## Change

- Candidate pool: bundled lists + Store candidates for the host + Wordlist
  files, deduped, capped.
- Buckets: inject up to 1024 `name=canary` pairs per request (where-specific
  injection: query, urlencoded/JSON body, cookie header, headers); halve on
  transport error or 4xx/413/431.
- Fingerprints (status + body sha256 + content-length); two baselines;
  interesting bucket → binary search → solo confirmation.
- Run manifest to runs.jsonl + structured result.

## Acceptance

httptest target that reacts (status/body change) to exactly one param name: the
run discovers it and nothing else; requests_sent sane; manifest line written.
