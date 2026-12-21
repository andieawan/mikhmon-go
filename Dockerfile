# syntax=docker/dockerfile:1
# Image OCI Mikhmon-Go — bisa dipakai Proxmox VE 9.1+ (CT dari image OCI), Docker, atau Podman.
FROM golang:1-alpine AS build
RUN apk add --no-cache build-base
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download || true
COPY . .
RUN CGO_ENABLED=1 go build -mod=mod -trimpath -tags "sqlite_omit_load_extension timetzdata" -ldflags "-s -w" -o /out/mikhmon-go .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata su-exec \
 && addgroup -S -g 1000 mikhmon && adduser -S -D -H -u 1000 -G mikhmon mikhmon && mkdir -p /data
COPY --from=build /out/mikhmon-go /usr/local/bin/mikhmon-go
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
ENV MG_ADDR=:8080 \
    MG_DATA=/data \
    TZ=Asia/Jakarta
VOLUME ["/data"]
EXPOSE 8080 51820/udp
LABEL org.opencontainers.image.title="Mikhmon-Go" \
      org.opencontainers.image.description="Panel Hotspot & PPP MikroTik (RouterOS v6/v7)" \
      org.opencontainers.image.source="https://github.com/andieawan/mikhmon-go" \
      org.opencontainers.image.licenses="GPL-2.0-or-later"
# entrypoint merapikan kepemilikan /data (termasuk volume lama milik root) lalu berjalan sebagai user mikhmon
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
