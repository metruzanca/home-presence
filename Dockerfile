# syntax=docker/dockerfile:1
# The binary is statically linked, so the runtime image needs no libc, no
# package manager, and no QEMU when building for arm/v6.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=arm
ARG TARGETVARIANT=v6
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV CGO_ENABLED=0
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags="-s -w" -o /out/home-presence ./cmd/home-presence

# Copy a CA bundle from the build platform. The router uses its own pinned CA,
# this is only for any future outbound TLS.
FROM --platform=$BUILDPLATFORM alpine:3.22 AS certs
RUN apk add --no-cache ca-certificates

FROM scratch
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/home-presence /home-presence
ENV HTTP_ADDR=0.0.0.0:8080 \
    DB_PATH=/data/tracker.db \
    TZ=UTC \
    LOG_LEVEL=info
VOLUME ["/data"]
EXPOSE 8080
USER 10001:10001
HEALTHCHECK --interval=60s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/home-presence", "-health"]
ENTRYPOINT ["/home-presence"]
