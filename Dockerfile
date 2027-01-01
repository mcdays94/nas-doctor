# Multi-stage multi-arch Dockerfile
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS TARGETARCH VERSION=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Cache buster: 2026-04-17-rc5

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -ldflags="-s -w -X main.version=${VERSION}" \
    -o /nas-doctor ./cmd/nas-doctor

# Runtime. Alpine 3.24 gets security fixes until 1 June 2028.
FROM alpine:3.24

LABEL org.opencontainers.image.title="NAS Doctor" \
      org.opencontainers.image.description="Local NAS diagnostic and monitoring tool with SMART analysis, Prometheus metrics, and webhook alerts" \
      org.opencontainers.image.url="https://github.com/mcdays94/nas-doctor" \
      org.opencontainers.image.source="https://github.com/mcdays94/nas-doctor" \
      org.opencontainers.image.vendor="mcdays94" \
      org.opencontainers.image.licenses="MIT" \
      net.unraid.docker.icon="https://raw.githubusercontent.com/mcdays94/nas-doctor/main/icons/icon3.png" \
      net.unraid.docker.webui="http://[IP]:8060/" \
      net.unraid.docker.managed="dockerman"

COPY --from=builder /nas-doctor /app/nas-doctor

# Critical packages
# Note: Alpine ships mtr only as "mtr" (not "mtr-tiny" like Debian) — in
# the community repo. See https://pkgs.alpinelinux.org/packages?name=mtr&branch=v3.24
# borgbackup: bundled in-image (issue #279) so users only need to mount
# their repo path. Alpine's community repo ships Borg musl-compiled,
# which avoids the glibc-vs-musl ABI mismatch that made the previous
# "mount the host borg binary" approach silently fail (#278 architecture
# correction on 2026-04-24).
# tini: see ENTRYPOINT.
RUN apk add --no-cache tini smartmontools docker-cli util-linux procps ca-certificates tzdata curl apcupsd nut tailscale mtr borgbackup
# Optional packages (may not be available on all architectures)
RUN apk add --no-cache hdparm iproute2 || true
RUN apk add --no-cache dmidecode ethtool || true
# Ookla speedtest CLI (for network speed test feature)
RUN ARCH=$(uname -m) && \
    if [ "$ARCH" = "x86_64" ]; then SARCH="x86_64"; \
    elif [ "$ARCH" = "aarch64" ]; then SARCH="aarch64"; \
    else SARCH=""; fi && \
    if [ -n "$SARCH" ]; then \
      curl -sL "https://install.speedtest.net/app/cli/ookla-speedtest-1.2.0-linux-${SARCH}.tgz" | tar xz -C /usr/local/bin speedtest && \
      chmod +x /usr/local/bin/speedtest; \
    fi || true

WORKDIR /app
VOLUME /data

ENV NAS_DOCTOR_LISTEN=":8060" \
    NAS_DOCTOR_DATA="/data" \
    NAS_DOCTOR_INTERVAL="30m" \
    TZ="UTC"

EXPOSE 8060

# Port-aware healthcheck: derives the port from NAS_DOCTOR_LISTEN so setting
# the env var (e.g. ":8067", "8067", "0.0.0.0:8067") keeps the healthcheck
# aligned with the actual listen address. Falls back to 8060 if unset/empty.
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD sh -c 'P="${NAS_DOCTOR_LISTEN##*:}"; P="${P:-8060}"; wget -q --tries=1 --spider "http://localhost:${P}/api/v1/health"' || exit 1

# tini starts NAS Doctor and clears the processes its tools leave behind. Every
# traceroute leaves one, because mtr doesn't wait for its DNS helper. Without
# pid: host, NAS Doctor would be process 1 and keep them all, until they reach
# the container's process limit and every traceroute check reports "down".
# -s is for pid: host, where tini isn't process 1 and would log a warning.
ENTRYPOINT ["/sbin/tini", "-s", "--", "/app/nas-doctor"]
