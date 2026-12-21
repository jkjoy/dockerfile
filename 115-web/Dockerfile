# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:24-alpine AS ui
WORKDIR /ui
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal/ internal/
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/web115 .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates su-exec tzdata && mkdir /config /downloads
WORKDIR /app
COPY --from=backend /out/web115 /app/web115
COPY LICENSE.115driver /app/licenses/115driver.txt
COPY --from=ui /ui/dist /app/web/dist
COPY --chmod=755 entrypoint.sh /entrypoint.sh
RUN sed -i 's/\r$//' /entrypoint.sh
ENV CONFIG_DIR=/config DOWNLOAD_DIR=/downloads LISTEN_ADDR=:8115 PUID=1000 PGID=1000
EXPOSE 8115
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s CMD wget -q -O /dev/null http://127.0.0.1:8115/api/session || exit 1
ENTRYPOINT ["/entrypoint.sh"]
