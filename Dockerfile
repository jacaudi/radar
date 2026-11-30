# syntax=docker/dockerfile:1.7

# The Go service image. Context is the repository root.
#
# go.mod's go line is 1.26.10 (huma needs it) and the build runs with
# GOTOOLCHAIN=local, so a builder older than 1.26.10 refuses to build rather
# than downloading a toolchain. golang:1.26 tracks the latest 1.26 patch.
ARG RADAR_SERVICE_VERSION=development
ARG RADAR_SERVICE_COMMIT=
ARG RADAR_SERVICE_DATE=

# The builder always runs on the build host's platform and cross-compiles
# (CGO_ENABLED=0), so a multi-arch build never emulates the Go toolchain.
FROM --platform=$BUILDPLATFORM golang:1.26 AS builder
ARG RADAR_SERVICE_VERSION
ARG RADAR_SERVICE_COMMIT
ARG RADAR_SERVICE_DATE
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
      -ldflags "-s -w -X main.version=${RADAR_SERVICE_VERSION} -X main.commit=${RADAR_SERVICE_COMMIT} -X main.date=${RADAR_SERVICE_DATE}" \
      -o /radar ./cmd/radar

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=builder /radar /radar
COPY NOTICE THIRD_PARTY_LICENSES /

EXPOSE 8080 9090

# The image has no shell or curl; the binary probes /health itself.
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/radar","healthcheck"]

ENTRYPOINT ["/radar"]
