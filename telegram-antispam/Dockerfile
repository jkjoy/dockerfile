FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && mkdir /data
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /telegram-antispam .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=10001:10001 /data /data
COPY --from=build /telegram-antispam /telegram-antispam
ENV GOMEMLIMIT=32MiB GOMAXPROCS=2 DB_PATH=/data/antispam.db
USER 10001:10001
ENTRYPOINT ["/telegram-antispam"]
