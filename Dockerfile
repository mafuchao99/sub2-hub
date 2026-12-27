# syntax=docker/dockerfile:1

# Stage 1: Build React 19 + Rsbuild frontend
FROM oven/bun:1-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/bun.lock* ./
RUN bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

# Stage 2: Build resvg CLI (Plan A SVG->PNG renderer) pinned to a reproducible version
FROM rust:1.85-alpine AS resvg-builder
RUN apk add --no-cache musl-dev
RUN cargo install --locked resvg --version 0.44.0 \
    && /usr/local/cargo/bin/resvg --version

# Stage 3: Build Go 1.25+ backend with embedded frontend dist
FROM golang:1.25-alpine AS go-builder
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN rm -rf webdist/dist && mkdir -p webdist/dist
COPY --from=web-builder /src/web/dist ./webdist/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/sub2-hub ./cmd/server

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
COPY --from=go-builder /out/sub2-hub /app/sub2-hub
RUN mkdir -p /app/data && chown -R sub2hub:sub2hub /app

USER sub2hub
EXPOSE 8090

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8090/healthz >/dev/null || exit 1

ENTRYPOINT ["/app/sub2-hub"]
