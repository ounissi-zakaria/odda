# Browser trusts the proxy CA through Chrome's SPKI allowlist

The browser reaches every HTTPS origin through odda's MITM proxy, whose
leaf certificates are signed by the per-config-home odda CA. The driver
previously set `ignoreHTTPSErrors`, which let patchright bypass the
blocking interstitial per target via CDP but left Chrome's visible
security state `insecure-broken`: the omnibox showed "Not secure", and
every certificate error was ignored, not just odda's.

Chrome's `--ignore-certificate-errors-spki-list` is now passed to the
browser with the base64 SHA-256 of the CA's `SubjectPublicKeyInfo`,
computed at launch from the same in-memory CA that signs the leaves. The
switch requires `--user-data-dir`, which odda always passes. Chrome's
`IgnoreErrorsCertVerifier` returns OK when any certificate in the
presented chain matches the allowlist; the proxy sends leaf + CA, so one
CA hash covers every host and every regenerated leaf. The CDP bypass is
gone, and the omnibox reports the connection as secure.

The allowlist is a chain-presence check, not a trust anchor: a
certificate chain that merely includes the public CA certificate is
accepted too. That does not widen the page trust boundary — browser TLS
terminates at the proxy, so origins never choose the chain Chrome sees —
and the CA private key stays at 0600. Nothing is installed into an OS or
NSS trust store; the trust is scoped to the browser process odda starts.
