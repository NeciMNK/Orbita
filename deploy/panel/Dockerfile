# syntax=docker/dockerfile:1
#
# Orbita panel with its web UI (Apache-2.0). Build it from the repository root:
#
#   docker build -f deploy/panel/Dockerfile --build-arg VERSION=v0.1.0 -t orbita-panel .
#   docker run -d --name orbita-panel --env-file /etc/orbita/panel.env \
#     -v orbita-data:/var/lib/orbita \
#     -p 127.0.0.1:8080:8080 -p 127.0.0.1:8081:8081 -p 8443:8443 orbita-panel
#
# Publish 8080 (admin) and 8081 (subscriptions) on loopback only, as above: both speak
# plain HTTP and need a TLS reverse proxy. 8443 is the node listener, which does its own
# mTLS and is used only if MASTER_ENDPOINTS is set.

# --- Web UI. The output does not depend on the architecture, so build it natively. ---
FROM --platform=$BUILDPLATFORM node:22-alpine AS ui
WORKDIR /src/frontend
# Copied first, so that dependencies are downloaded again only when they change.
COPY frontend/package.json frontend/package-lock.json ./
# "ci" installs exactly the locked versions that passed the license check.
RUN npm ci --no-audit --no-fund
COPY frontend/ ./
# The API docs page of the UI imports it.
COPY api/openapi.yaml /src/api/openapi.yaml
RUN npm run build

# --- Panel binary, cross-compiled for the target architecture. ---
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
WORKDIR /src
# Fail instead of silently downloading another toolchain.
ENV GOTOOLCHAIN=local CGO_ENABLED=0
# The pattern also matches go.sum as soon as the module has dependencies.
COPY go.mod go.su[m] ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# Contains the node installer that the panel embeds.
COPY deploy/node/ deploy/node/
ARG TARGETOS TARGETARCH
ARG VERSION=0.1.0-dev
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=$VERSION" -o /out/orbita-panel ./cmd/panel

# --- Runtime image. ---
FROM alpine:3.21
LABEL org.opencontainers.image.title="orbita-panel" \
      org.opencontainers.image.licenses="Apache-2.0"
# The panel calls HTTPS APIs (DNS provider, webhooks, Telegram) and must verify them.
RUN apk add --no-cache ca-certificates \
 && addgroup -S -g 10001 orbita \
 && adduser -S -D -H -u 10001 -G orbita -h /var/lib/orbita orbita \
 # A new volume inherits owner and mode. It will hold the private key of the cluster CA.
 && install -d -m 0700 -o orbita -g orbita /var/lib/orbita
COPY LICENSE /usr/share/licenses/orbita/LICENSE
# Both belong to root, so a compromised panel cannot replace its own code or the UI.
COPY --from=build /out/orbita-panel /usr/local/bin/orbita-panel
COPY --from=ui /src/frontend/dist /srv/orbita/dist

# The panel listens on loopback by default, which cannot be reached from outside a
# container. Do not set the listen addresses in the env file of a container.
ENV PANEL_LISTEN_ADDR=:8080 \
    SUB_LISTEN_ADDR=:8081 \
    NODE_LISTEN_ADDR=:8443 \
    ORBITA_DATA_DIR=/var/lib/orbita \
    ORBITA_PLUGINS_DIR=/etc/orbita/plugins.d \
    ORBITA_STATIC_DIR=/srv/orbita/dist

USER orbita
WORKDIR /var/lib/orbita
VOLUME /var/lib/orbita
EXPOSE 8080 8081 8443
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/api/v1/health || exit 1
# Exec form: the panel receives SIGTERM itself and shuts down gracefully.
ENTRYPOINT ["/usr/local/bin/orbita-panel"]
