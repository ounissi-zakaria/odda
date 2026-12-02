# Flow attribution rides per-browser proxy listeners

Supersedes ADR-0031 (proxy credentials seeded by a canary request). Each
browser gets its own proxy listener, created before Chrome launches and
closed when the browser closes; the connection's accepting listener is the
browser's identity, stamped into `browser_id` at capture time. One ambient
listener exists from boot and serves `proxy_url` for everything that is not a
browser (`request_send`, curl, hand-routed clients): its flows carry a null
`browser_id`. The hand-rolled proxy (ADR-0048) made this the cheap option:
a listener-to-browser map and accept-time attribution, with no canary goto, no
407 challenge, no coupling to the driver's proxy-auth machinery, and total
coverage — launch-time telemetry is attributed, where the canary's
pre-seeding traffic fell to null. ADR-0031's objections dissolve with
mitmproxy: there is no mode list to rewrite on an upstream flip (every
listener shares the upstream configuration), and listener lifecycle is one
map entry under the browser manager's. The accepted cost is one loopback port
per open browser, and the ambient listener staying up for the session.
