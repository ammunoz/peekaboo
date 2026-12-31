# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run typecheck && npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG REVISION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/embed.go web/embed.go
COPY --from=web /src/web/dist web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION -X main.commit=$REVISION" -o /out/peekaboo ./cmd/peekaboo

FROM alpine:3.25
ARG VERSION=dev
ARG REVISION=dev
LABEL org.opencontainers.image.title="Peekaboo" \
      org.opencontainers.image.description="Self-hosted LiveOps dashboard for Godot games" \
      org.opencontainers.image.url="https://github.com/ammunoz/peekaboo" \
      org.opencontainers.image.source="https://github.com/ammunoz/peekaboo" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"
RUN addgroup -S -g 10001 peekaboo && adduser -S -D -H -u 10001 -G peekaboo peekaboo \
 && install -d -o peekaboo -g peekaboo -m 0700 /var/lib/peekaboo /var/backups/peekaboo
COPY --from=build /out/peekaboo /usr/local/bin/peekaboo
USER 10001:10001
ENTRYPOINT ["peekaboo"]
CMD ["serve", "--config", "/etc/peekaboo/peekaboo.toml", "--helper-socket", "", "--adapters-dir", ""]
