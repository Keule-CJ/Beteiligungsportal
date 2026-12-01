# syntax=docker/dockerfile:1

FROM golang:1.23-alpine AS builder
WORKDIR /src

COPY go.mod ./
COPY . .
RUN go mod tidy && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/welldone . && \
    mkdir -p /out/dirs/data /out/dirs/run/app /out/dirs/tmp && \
    chown -R 10001:10001 /out/dirs && \
    chmod 1777 /out/dirs/tmp

FROM scratch
COPY --from=builder /out/welldone /welldone
COPY --from=builder --chown=10001:10001 /out/dirs/ /

ENV DATA_DIR=/data \
    PORT=8080 \
    TMPDIR=/tmp

USER 10001:10001
EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/welldone"]
