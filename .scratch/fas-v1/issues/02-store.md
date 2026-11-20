# Store

Status: resolved

## Target

`internal/store` — `.odda/fas/` JSONL appenders.

## Change

- Files: links.jsonl, words.jsonl, candidates.jsonl, secrets.jsonl, runs.jsonl.
- Append-once semantics: boot-load existing values into in-memory sets; append
  only new. Line shapes per spec.
- runs.jsonl appends run manifests verbatim.

## Acceptance

New value appended once; reload after reopen does not re-append; runs lines
round-trip.
