# Multi-stage build for Zen WhatsApp Bridge (Go + whatsmeow)
FROM golang:alpine AS builder

WORKDIR /src

ENV GOTOOLCHAIN=auto

RUN apk add --no-cache ca-certificates git tzdata

COPY go.mod ./
COPY *.go ./

# Fetch latest compatible whatsmeow + modernc.org/sqlite + protobuf and generate go.sum
RUN go get go.mau.fi/whatsmeow@latest modernc.org/sqlite@latest google.golang.org/protobuf@latest && \
    go mod tidy && \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/zen-wa-bridge .

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata curl && \
    addgroup -g 1001 -S zenbridge && \
    adduser -u 1001 -S zenbridge -G zenbridge && \
    mkdir -p /data/sessions && \
    chown -R zenbridge:zenbridge /data

ENV TZ=Asia/Jakarta \
    PORT=8085 \
    DATA_DIR=/data

WORKDIR /app
COPY --from=builder /out/zen-wa-bridge /app/zen-wa-bridge

USER zenbridge

VOLUME ["/data"]
EXPOSE 8085

HEALTHCHECK --interval=20s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fs http://127.0.0.1:8085/healthz || exit 1

ENTRYPOINT ["/app/zen-wa-bridge"]
