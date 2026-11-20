# Replay never follows redirects

`NewSender` sets `CheckRedirect` to return `http.ErrUseLastResponse`, so a
replay sees the immediate response verbatim. A redirect is a fingerprint
signal (status + body + length differ), which is what the guess engine
consumes.

Following redirects (Go's `http.Client` default) loses discoveries: a
hidden input whose effect is a self-referential redirect (scheme
normalization like `X-Forwarded-Scheme`, trailing-slash canonicalization,
auth redirects) sends the client into a loop that ends in "stopped after
10 redirects". The engine classifies transport errors as size failures
and halves the bucket, silently discarding the name. Found live on the
PortSwigger "Web cache poisoning with multiple headers" lab: 240 requests,
zero discoveries, while solo probes of the responsible header returned
302 ten times each in capture.

Considered: distinguishing redirect-loop errors from real size failures
in the engine. Rejected: the redirect-following itself also multiplies
traffic (10 requests per probe) and would still hide the immediate
response behind the final hop.
