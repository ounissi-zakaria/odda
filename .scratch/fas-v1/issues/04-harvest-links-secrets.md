# Harvest: links + secrets (incl. jsluice)

Status: resolved

## Target

`internal/harvest` — Link and Secret extraction; jsluice wrapper.

## Change

- Links: regex pass on all text bodies (absolute/relative/path-shaped strings,
  scheme exclusions data:/javascript:/mailto:/tel:), goquery href/src/action on
  HTML; jsluice `GetURLs` on JS bodies and inline scripts.
- Secrets: jsluice `GetSecrets` on JS; curated regex set (AWS AKIA, GitHub ghp_,
  GCP AIza, private key blocks, JWTs) on all text bodies, with kind+severity.

## Acceptance

JS fixture yields the concatenated-assignment URL and its secret; HTML/JSON
fixtures yield href/script-src links; regex pass finds path-shaped strings.
