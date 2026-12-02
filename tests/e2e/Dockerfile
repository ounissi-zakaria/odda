# e2e runner image. Tooling only: Go + C toolchain, Chrome, TigerVNC's Xvnc for the
# per-browser virtual displays (ADR-0040), Node for the embedded patchright driver.
# The repo is bind-mounted at /app at run time — see AGENTS.md.
FROM golang:1.26-bookworm

# curl + gnupg import Chrome's signing key; Xvnc serves the virtual displays.
RUN apt-get update && apt-get install -y --no-install-recommends \
        curl gnupg tigervnc-standalone-server \
    && rm -rf /var/lib/apt/lists/*

# Google Chrome from Google's apt repo — the same channel odda expects on the host.
RUN curl -fsSL https://dl.google.com/linux/linux_signing_key.pub \
        | gpg --dearmor -o /usr/share/keyrings/google-chrome.gpg \
    && echo "deb [arch=amd64 signed-by=/usr/share/keyrings/google-chrome.gpg] http://dl.google.com/linux/chrome/deb/ stable main" \
        > /etc/apt/sources.list.d/google-chrome.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends google-chrome-stable \
    && rm -rf /var/lib/apt/lists/*

# Node runs the driver shim (node_modules/patchright is embedded in the odda binary).
# Copied from the official image so the version is pinned by tag, not by a script.
COPY --from=node:24-bookworm-slim /usr/local/bin/node /usr/local/bin/node

# uid 1000 keeps the bind-mounted repo writable for the usual desktop user. The two
# cache dirs are pre-owned so named volumes mounted over them are writable too:
# /go/pkg/mod (module cache) and ~/.cache (Go build cache + materialized driver tree).
# /tmp/.X11-unix must pre-exist: Xvnc does not create it as non-root.
RUN useradd -m -u 1000 -s /bin/bash odda \
    && mkdir -p /go/pkg/mod /home/odda/.cache \
    && chown odda:odda /go/pkg/mod /home/odda/.cache \
    && mkdir -m 1777 -p /tmp/.X11-unix
USER odda
WORKDIR /app

CMD ["go", "test", "./tests/e2e"]
