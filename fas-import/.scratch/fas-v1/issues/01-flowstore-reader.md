# Flowstore reader

Status: resolved

## Target

`internal/flowstore` — read-only access to odda's `.odda/`.

## Change

- Parse `flows/flows.jsonl` lines into Flow records (id, method, scheme, host,
  port, path, browser_id, status_code, body_file, error, ws).
- Load a Flow dir: raw `request` bytes, `response_headers` (parse to get
  content-type), body via `body_file` (resolve against data dir).
- Data dir resolution mirrors odda: `Path.cwd()/.odda`.

## Acceptance

Fixture `.odda` tree: index lines parse to records; pre-existing flows
readable; error/ws records flaggable; bodies resolve via body_file.
