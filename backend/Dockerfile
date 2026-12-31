# syntax=docker/dockerfile:1
# The builder runs on the build machine and cross-compiles for the target platform.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH
ARG TARGETVARIANT

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOARM=${TARGETVARIANT#v} \
  go build -o /docker-cd ./cmd/docker-cd

# -------------------------------------------------------------------
FROM docker:29.10.2-cli

# Install docker compose plugin
RUN apk add --no-cache docker-cli-compose

COPY --from=builder /docker-cd /usr/local/bin/docker-cd

ENV PORT=8080
EXPOSE 8080

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s \
  CMD wget -q --spider http://localhost:${PORT}/ || exit 1

ENTRYPOINT ["docker-cd"]
