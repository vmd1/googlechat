FROM golang:1.27-alpine3.23 AS builder

RUN apk add --no-cache git ca-certificates build-base

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN ./build.sh

FROM alpine:3.23

ENV UID=1337 \
    GID=1337

RUN apk add --no-cache ffmpeg su-exec ca-certificates bash jq yq-go curl

COPY --from=builder /build/mautrix-googlechat /usr/bin/mautrix-googlechat
COPY --from=builder /build/docker-run.sh /docker-run.sh
VOLUME /data
WORKDIR /data

CMD ["/docker-run.sh"]
