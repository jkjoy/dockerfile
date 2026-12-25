FROM golang:1.24-alpine AS builder
WORKDIR /src/gomail
COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./
RUN go build -o gomail .

FROM alpine:latest
WORKDIR /app

COPY --from=builder /src/gomail/gomail .

EXPOSE 8080
CMD ["./gomail"]
