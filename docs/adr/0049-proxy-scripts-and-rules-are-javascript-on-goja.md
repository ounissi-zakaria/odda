# Proxy-scripts and scanner rules are JavaScript on goja

Supersedes ADR-0018's file format (mitmproxy `-s` addons) and ADR-0035 (rules
as Python registrations); their scope and trust decisions stand. Both
extension surfaces — proxy-script hooks and scanner rules — are JavaScript
programs evaluated by goja, a pure-Go ES2015+ engine, in the `odda mcp`
process. JavaScript because the material odda handles is mostly JavaScript
(pages, inline scripts, bundles), because agents write it without a translation
step, and because one engine serves both surfaces. Rejected: Lua (gopher-lua:
a second language for authors, Lua 5.1 semantics), Starlark and CEL (no regex
heritage to speak of), WebAssembly (a toolchain between the author and the
rule), Yaegi (a Go dialect, interpreted). The host, not the engine, provides
what rules need: Python/Perl-flavoured regexes compiled by the host (RE2 for
the shapes it scans, regexp2 for backreferences and lookarounds), so the
existing rule corpus' patterns carry over unchanged; `read_dataset`, `sha1`,
`sha256`, `b64decode`, `inflate`, `unquote`, `escape_re`, `compile_pattern`,
`passes_literal_gates` and `log` for rules; `log` and `fs.read` for
proxy-scripts; nothing else — no `fetch`, no timers, no
`require`. Every hook and every `scan` runs under a 5 s interrupt and a throw
is contained to that script or rule, so a bad extension can never stall the
proxy or the scan drain. The trust boundary is unchanged from ADR-0018: an
installed script runs with the server's privileges.
