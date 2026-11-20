# Harvest: words + candidates

Status: resolved

## Target

`internal/harvest` — Words and Candidates extraction from a Flow.

## Change

- Words: tokenize request+response text (`[a-zA-Z0-9_-]+`, `[a-zA-Z0-9]+`,
  min length 3).
- Candidates: nested JSON keys as `parent[child]`, HTML form element `name`
  attrs, `a[href]` query keys, request query keys, urlencoded body keys,
  cookie names.

## Acceptance

Fixture HTML/JSON/request bodies yield the literal expected Word and Candidate
sets (worked examples, not recomputed).
