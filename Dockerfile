# Build stage - use BUILDPLATFORM for native compilation speed
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

# Target architecture arguments for cross-compilation
ARG TARGETPLATFORM
ARG TARGETOS
ARG TARGETARCH

# Install build dependencies
RUN apk add --no-cache git ca-certificates tzdata

WORKDIR /app

# Copy go mod files first for better caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build the application for target architecture
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build \
    -ldflags "-s -w -X github.com/Rorqualx/flaresolverr-go/pkg/version.Version=${VERSION}" \
    -o /flaresolverr \
    ./cmd/flaresolverr

# Final stage - official Debian Bookworm Chromium runtime with dumb-init reaper
FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    chromium \
    dumb-init \
    fonts-liberation \
    fonts-noto-cjk \
    fonts-noto-core \
    libasound2 \
    libatk-bridge2.0-0 \
    libcups2 \
    libdrm2 \
    libegl-mesa0 \
    libgbm1 \
    libgl1-mesa-dri \
    libnss3 \
    libxcomposite1 \
    libxdamage1 \
    libxkbcommon0 \
    libxrandr2 \
    libxss1 \
    libxtst6 \
    wget \
    xauth \
    xvfb && \
    rm -rf /var/lib/apt/lists/*

# Fail the build if the system Chromium binary cannot start
RUN /usr/bin/chromium --version

# Create non-root user
RUN groupadd -g 1000 flaresolverr && \
    useradd -m -u 1000 -g flaresolverr -s /bin/sh flaresolverr

# Copy binary from builder
COPY --from=builder /flaresolverr /usr/local/bin/flaresolverr

# Copy entrypoint script
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh

# Set system Debian Chromium binary path
ENV BROWSER_PATH=/usr/bin/chromium

# Server settings
ENV HOST=0.0.0.0 \
    PORT=8191

# Browser settings - HEADLESS=false uses xvfb for virtual display
ENV HEADLESS=false \
    BROWSER_POOL_SIZE=0 \
    BROWSER_POOL_TIMEOUT=30s \
    MAX_MEMORY_MB=4096

# Session settings
ENV SESSION_TTL=30m \
    SESSION_CLEANUP_INTERVAL=1m \
    MAX_SESSIONS=20

# Timeout settings
ENV DEFAULT_TIMEOUT=60s \
    MAX_TIMEOUT=300s

# Logging
ENV LOG_LEVEL=info \
    LOG_HTML=false

# Security (Rate limiting)
ENV RATE_LIMIT_ENABLED=true \
    RATE_LIMIT_RPM=60

# Display settings for xvfb
ENV DISPLAY=:99

# WebGL/Mesa software settings when GPU compositing is enabled
ENV LIBGL_ALWAYS_SOFTWARE=1 \
    GALLIUM_DRIVER=llvmpipe \
    LP_NUM_THREADS=2

# Create directories and set permissions
RUN mkdir -p /home/flaresolverr/.cache /tmp/.X11-unix /tmp/rod && \
    chown -R flaresolverr:flaresolverr /home/flaresolverr /tmp/rod && \
    chmod 1777 /tmp/.X11-unix

# Ephemeral mount point for Rod user-data directories
VOLUME ["/tmp/rod"]

# Switch to non-root user
USER flaresolverr

# Expose ports (main API and metrics)
EXPOSE 8191 8192

# Health check against IPv4 loopback
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s --retries=3 \
    CMD wget -q -T 5 --spider "http://127.0.0.1:${PORT:-8191}/health" || exit 1

# Use dumb-init as PID 1 to reap orphaned Chromium subprocesses and forward signals
ENTRYPOINT ["/usr/bin/dumb-init", "--"]
CMD ["/usr/local/bin/docker-entrypoint.sh"]
