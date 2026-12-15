# ─── Build Stage ─────────────────────────────────────────────────────────────
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

WORKDIR /app

RUN apk upgrade --no-cache \
  && apk add --no-cache git ca-certificates tzdata

# 依存キャッシュレイヤー (go.mod/go.sum が変わった時だけ再取得)
COPY go.mod go.sum ./
RUN go mod download

# ソースをコピーしてビルド
COPY . .

ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build -ldflags="-s -w" -o tollgate cmd/server/main.go

# ─── Runtime Stage ───────────────────────────────────────────────────────────
FROM alpine:3.25

WORKDIR /app

RUN apk upgrade --no-cache \
  && apk add --no-cache ca-certificates tzdata \
  && addgroup -S appgroup \
  && adduser -S appuser -G appgroup \
  && mkdir -p /data \
  && chown -R appuser:appgroup /app /data

COPY --from=builder /app/tollgate /app/tollgate
RUN chown appuser:appgroup /app/tollgate

USER appuser

ENV PORT=8000

EXPOSE 8000

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -q --spider http://localhost:8000/livez || exit 1

CMD ["/app/tollgate"]
