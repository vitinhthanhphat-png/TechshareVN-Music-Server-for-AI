# syntax=docker/dockerfile:1

# ==============================================================================
# Stage 1: Build static Go binary (cross-compiled natively on BUILDPLATFORM)
# ==============================================================================
FROM --platform=$BUILDPLATFORM golang:1.23-bookworm AS builder

WORKDIR /src

COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/ ./web/
COPY worker/ ./worker/

ARG TARGETOS
ARG TARGETARCH
ARG APP_VERSION=1.0.5

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config.AppVersion=${APP_VERSION}" \
    -o /out/music-server ./cmd/server

# ==============================================================================
# Stage 2: Minimal runtime image (linux/amd64, linux/arm64)
# ==============================================================================
FROM debian:bookworm-slim

ARG TARGETARCH
ARG APP_VERSION=1.0.5

LABEL org.opencontainers.image.title="TechshareVN - Music Server for AI" \
      org.opencontainers.image.description="Self-hosted music & YouTube streaming server for Phicomm R1 / Xiaozhi AI speakers" \
      org.opencontainers.image.version="${APP_VERSION}" \
      org.opencontainers.image.licenses="Unlicense" \
      org.opencontainers.image.source="https://github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI"

ENV DEBIAN_FRONTEND=noninteractive \
    DATA_DIR=/data \
    MUSIC_DIR=/data/music \
    DENO_DIR=/data/runtime/deno \
    TZ=Asia/Ho_Chi_Minh

RUN apt-get update && apt-get install -y --no-install-recommends \
      ffmpeg \
      python3-minimal \
      python3-venv \
      python3-pip \
      curl \
      unzip \
      tzdata \
      ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Install official latest Deno binary matching TARGETARCH (JS runtime for yt-dlp)
RUN set -eux; \
    ARCH="${TARGETARCH:-$(dpkg --print-architecture)}"; \
    case "${ARCH}" in \
      amd64) DENO_ARCH="x86_64-unknown-linux-gnu" ;; \
      arm64) DENO_ARCH="aarch64-unknown-linux-gnu" ;; \
      *) echo "Unsupported TARGETARCH: ${ARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/denoland/deno/releases/latest/download/deno-${DENO_ARCH}.zip" -o /tmp/deno.zip; \
    unzip -q -o /tmp/deno.zip -d /usr/local/bin deno; \
    chmod 0755 /usr/local/bin/deno; \
    rm -f /tmp/deno.zip

# Seed yt-dlp virtual environment (copied to /data/ytdlp/.venv on first start)
RUN python3 -m venv /opt/ytdlp-seed/.venv \
    && /opt/ytdlp-seed/.venv/bin/pip install --no-cache-dir --upgrade "yt-dlp[default]"

COPY --from=builder /out/music-server /usr/local/bin/music-server

RUN chmod 0755 /usr/local/bin/music-server \
    && mkdir -p /data/music /data/config /data/bin /data/ytdlp /data/runtime

EXPOSE 8765

VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -fsS http://127.0.0.1:8765/health || exit 1

ENTRYPOINT ["/usr/local/bin/music-server", "--supervise"]
