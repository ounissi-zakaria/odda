# Watcher

Status: resolved

## Target

`internal/watcher` — forward-only ingestion loop.

## Change

- Baseline = index byte offset at start; poll flows.jsonl every 500ms; parse
  complete new lines; ingest each Flow into the Store (skip error/ws records).
- flock `.odda/fas/.lock`: non-blocking; on failure defer and retry every 30s.

## Acceptance

Appended lines ingested once; pre-baseline lines never ingested; second
ingester (held lock) defers; error/ws records skipped.
