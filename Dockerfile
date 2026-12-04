# syntax=docker/dockerfile:1

# Builds the dashboard SPA (see frontend/) into internal/backup/webui/dist,
# which the Go builder stage below embeds via go:embed — that directive
# fails to compile without it, since dist/ isn't committed (see .gitignore).
# Pinned (major/minor) so builds are reproducible and Dependabot can bump
# them; keep node in step with frontend/.nvmrc.
FROM node:26-alpine AS frontend-builder

WORKDIR /src/frontend

# Dependencies first, so source-only changes reuse the npm ci layer.
COPY frontend/package.json frontend/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY frontend/ .
RUN npm run build

FROM golang:1.27-alpine AS builder

WORKDIR /src

ARG VERSION=dev
ARG COMMIT=unknown

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=frontend-builder /src/internal/backup/webui/dist internal/backup/webui/dist

# CGO is off on purpose: the sqlite driver (modernc.org/sqlite) is pure Go,
# so the binary builds static with no libc/gcc dependency in the final image.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X nilswitt.dev/go-backup-tool/internal/version.Version=${VERSION} -X nilswitt.dev/go-backup-tool/internal/version.Commit=${COMMIT}" -o /out/go-backup-tool ./cmd/go-backup-tool

# 3.25 or later: its GnuPG 2.5 can encrypt to Kyber (ML-KEM) keys, which
# GnuPG 2.4 lists as unusable.
FROM alpine:3.25

# ca-certificates: TLS to S3-compatible/remote endpoints.
# gnupg: go-backup-tool shells out to the "gpg" binary to encrypt every backup.
RUN apk add --no-cache ca-certificates gnupg tzdata \
    && addgroup -S backup && adduser -S backup -G backup

COPY --from=builder /out/go-backup-tool /usr/local/bin/go-backup-tool
COPY docker-entrypoint.sh docker-healthcheck.sh /usr/local/bin/
RUN chmod +x /usr/local/bin/docker-entrypoint.sh /usr/local/bin/docker-healthcheck.sh

# The config file's directory also holds the sqlite state/retention
# databases go-backup-tool writes next to it, so mount both a config.yaml
# and a persistent volume at /data (default -config path is config.yaml,
# resolved relative to this working directory).
WORKDIR /data
RUN chown backup:backup /data
USER backup

# Only used when the config file sets listen: (disabled by default).
EXPOSE 8080

# docker-healthcheck.sh runs `go-backup-tool health` against the web UI's
# GET /api/health (up, state db reachable). Without the web UI there is
# nothing to probe, so it reports healthy; see the script for details.
HEALTHCHECK --interval=30s --timeout=10s --start-period=30s --retries=3 \
    CMD ["/usr/local/bin/docker-healthcheck.sh"]

# docker-entrypoint.sh imports every public key file under GPG_KEYS_DIR
# (default /data/keys) into GNUPGHOME (default /data/.gnupg, persisted on
# the same volume as /data) before exec'ing go-backup-tool, so recipients:
# in config.yaml can reference keys dropped into that directory instead of
# requiring a pre-built image/keychain.
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
