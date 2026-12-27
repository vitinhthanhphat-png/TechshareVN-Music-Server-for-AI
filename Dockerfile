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
ARG APP_VERSION=1.2.4

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config.AppVersion=${APP_VERSION}" \
    -o /out/music-server ./cmd/server

# ==============================================================================
# Stage 2: Official bgutil PO Token Provider (Deno runtime + BotGuard generator)
# ==============================================================================
FROM brainicism/bgutil-ytdlp-pot-provider:2.0.2-deno AS pot-provider

# ==============================================================================
# Stage 3: Minimal runtime image (linux/amd64, linux/arm64)
# ==============================================================================
FROM debian:bookworm-slim

ARG TARGETARCH
ARG APP_VERSION=1.2.4

LABEL org.opencontainers.image.title="TechshareVN - Music Server for AI" \
      org.opencontainers.image.description="Self-hosted music & YouTube streaming server for Phicomm R1 / Xiaozhi AI speakers" \
      org.opencontainers.image.version="${APP_VERSION}" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later" \
      org.opencontainers.image.source="https://github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI"

ENV DEBIAN_FRONTEND=noninteractive \
    DATA_DIR=/data \
    MUSIC_DIR=/data/music \
    DOWNLOADS_DIR=/data/downloads \
    DENO_DIR=/data/runtime/deno \
    TZ=Asia/Ho_Chi_Minh

RUN apt-get update && apt-get install -y --no-install-recommends \
      ffmpeg \
      python3-minimal \
      python3-venv \
      python3-pip \
      curl \
      tzdata \
      ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Copy Deno runtime and bgutil PO Token server (always bound to 127.0.0.1:4416 by Go supervisor)
COPY --from=pot-provider /usr/bin/deno /usr/local/bin/deno
COPY --from=pot-provider /app /opt/bgutil-pot

RUN chmod 0755 /usr/local/bin/deno \
    && /usr/local/bin/deno --version \
    && test -f /opt/bgutil-pot/src/main.ts \
    && test -d /opt/bgutil-pot/node_modules \
    && test -d /opt/bgutil-pot/.cache/deno \
    && if [ "${TARGETARCH}" = "amd64" ]; then \
         cd /opt/bgutil-pot \
         && DENO_DIR=/opt/bgutil-pot/.cache/deno DENO_NO_PROMPT=1 DENO_NO_UPDATE_CHECK=1 \
            /usr/local/bin/deno cache --frozen src/main.ts \
         && DENO_DIR=/opt/bgutil-pot/.cache/deno DENO_NO_PROMPT=1 DENO_NO_UPDATE_CHECK=1 \
            /usr/local/bin/deno run --allow-env --allow-net \
            --allow-ffi=/opt/bgutil-pot/node_modules --allow-read=/opt/bgutil-pot \
            /opt/bgutil-pot/src/main.ts --help >/dev/null; \
       fi

# Seed yt-dlp virtual environment and install system-wide bgutil PO Token plugin
# so both fresh installs and existing /data/ytdlp/.venv volumes load it automatically.
RUN python3 -m venv /opt/ytdlp-seed/.venv \
    && /opt/ytdlp-seed/.venv/bin/pip install --no-cache-dir --upgrade "yt-dlp[default]" \
    && mkdir -p /etc/yt-dlp/plugins/bgutil-ytdlp-pot-provider \
    && /opt/ytdlp-seed/.venv/bin/pip install --no-cache-dir --no-deps \
       --target /etc/yt-dlp/plugins/bgutil-ytdlp-pot-provider \
       "bgutil-ytdlp-pot-provider==2.0.2" \
    && /opt/ytdlp-seed/.venv/bin/python3 -c "import yt_dlp; from yt_dlp.plugins import load_all_plugins; load_all_plugins(); import yt_dlp_plugins.extractor.getpot_bgutil as g; print('bgutil plugin ok:', g.__version__)"

COPY --from=builder /out/music-server /usr/local/bin/music-server

RUN chmod 0755 /usr/local/bin/music-server \
    && mkdir -p /data/music /data/downloads /data/config /data/bin /data/ytdlp /data/runtime

EXPOSE 8765

VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -fsS http://127.0.0.1:8765/health || exit 1

ENTRYPOINT ["/usr/local/bin/music-server", "--supervise"]
