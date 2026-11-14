# Single source of truth for the Go toolchain: the Makefile reads this line.
ARG GO_IMAGE=golang:1.27.4-bookworm

# The build stage runs on the builder's own platform and cross-compiles, so a
# multi-platform build needs no emulation.
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -buildvcs=false \
      -ldflags "-s -w \
        -X github.com/alexremn/cardinalityd/internal/buildinfo.Version=${VERSION} \
        -X github.com/alexremn/cardinalityd/internal/buildinfo.Commit=${COMMIT} \
        -X github.com/alexremn/cardinalityd/internal/buildinfo.Date=${DATE}" \
      -o /out/cardinalityd ./cmd/cardinalityd

# distroless static: CA certificates, no shell, non-root user (uid 65532).
# Digest of the multi-arch index for gcr.io/distroless/static-debian12:nonroot,
# from `docker buildx imagetools inspect <tag>` on 2026-11-14.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
ARG COMMIT=none
LABEL org.opencontainers.image.title="cardinalityd" \
      org.opencontainers.image.description="Cardinality analysis for Prometheus and OpenMetrics metrics" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/alexremn/cardinalityd" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}"
COPY --from=build /out/cardinalityd /cardinalityd
USER nonroot:nonroot
ENTRYPOINT ["/cardinalityd"]
