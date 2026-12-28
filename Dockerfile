# syntax=docker/dockerfile:1

# Stage 1: Build React 19 + Rsbuild frontend
FROM oven/bun:1-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/bun.lock* ./
RUN --mount=type=cache,target=/root/.bun/install/cache \
    bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

# Stage 2: Build resvg CLI (Plan A SVG->PNG renderer) pinned to a reproducible version
FROM rust:1.85-alpine AS resvg-builder
RUN apk add --no-cache musl-dev
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/usr/local/cargo/git \
    cargo install --locked resvg --version 0.44.0 \
    && /usr/local/cargo/bin/resvg --version

# Stage 3: Build Go 1.25+ backend with embedded frontend dist
FROM golang:1.25-alpine AS go-builder
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY backend/ ./
RUN rm -rf webdist/dist && mkdir -p webdist/dist
COPY --from=web-builder /src/web/dist ./webdist/dist
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/sub2-hub ./cmd/server

# Stage 4: Minimal production runtime with resvg + CJK/Latin fonts
FROM alpine:3.21
RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    wget \
    fontconfig \
    ttf-dejavu \
    font-noto-cjk

COPY --from=resvg-builder /usr/local/cargo/bin/resvg /usr/local/bin/resvg
RUN /usr/local/bin/resvg --version

RUN adduser -D -u 10001 sub2hub
WORKDIR /app
# P1-22: Keep binary owned by root (0755) and only grant sub2hub write access to /app/data.
COPY --from=go-builder --chmod=0755 /out/sub2-hub /app/sub2-hub
RUN mkdir -p /app/data && chown sub2hub:sub2hub /app/data

USER sub2hub
ENV PORT=8090
EXPOSE 8090

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD sh -c 'wget -qO- "http://127.0.0.1:${PORT:-8090}/readyz" >/dev/null || exit 1'

ENTRYPOINT ["/app/sub2-hub"]
