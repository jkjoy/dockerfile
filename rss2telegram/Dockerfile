FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod *.go ./
RUN mkdir -m 0700 /data && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /rss2telegram .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=10001:10001 /data /data
COPY --from=build /rss2telegram /rss2telegram
ENV DATA_DIR=/data GOMEMLIMIT=32MiB GOMAXPROCS=2
USER 10001:10001
ENTRYPOINT ["/rss2telegram"]
