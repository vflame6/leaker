# One file, two images:
#
#   docker build -t leaker .       leaker built from this source tree (default)
#   docker build --target release  the published image; GoReleaser builds it
#                                  from the release binaries (.goreleaser.yaml)

# What both images share.
FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc AS base
RUN apk add --no-cache ca-certificates \
    && adduser -D -u 1000 -s /sbin/nologin app
USER app
ENTRYPOINT ["leaker"]

# The published image. GoReleaser (dockers_v2) puts the binary of every
# platform in the build context.
FROM base AS release
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/leaker /usr/local/bin/leaker

# Build from source. Only what the build needs is copied, so the build context
# needs no .dockerignore; a new top-level package needs a COPY line here.
FROM golang:1.27-alpine AS build
ENV CGO_ENABLED=0
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY cmd ./cmd
COPY logger ./logger
COPY runner ./runner
COPY utils ./utils
# VERSION is the release tag; pass it with --build-arg.
ARG VERSION=dev
RUN go build -trimpath -ldflags "-s -w -X github.com/vflame6/leaker/cmd.VERSION=${VERSION}" -o leaker .

# The default target: the image built from source.
FROM base
COPY --from=build /app/leaker /usr/local/bin/leaker
