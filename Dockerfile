# syntax=docker/dockerfile:1

# Build stage: runs on the build host's platform and cross-compiles for the target, so
# `docker buildx build --platform linux/amd64,linux/arm64` does not emulate the Go toolchain.
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# Same flags as `make build`; the Makefile variables are overridden by the build args.
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH make build VERSION="$VERSION" COMMIT="$COMMIT" DATE="$DATE" \
 && mkdir -p /out/data \
 && mv mimamori /out/mimamori

# Runtime stage: no shell, no package manager, runs as the distroless "nonroot" user (65532).
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build /out/mimamori /usr/local/bin/mimamori

# /data holds the SQLite database and all settings. No config file is needed (ADR 0006);
# optionally mount a folder at /config for *_file secrets. The library is not declared here:
# mount it and set its path in the web UI, see deploy/compose.yaml.
VOLUME ["/data"]

# Listen on all interfaces inside the container and keep state in /data.
ENV MIMAMORI_LISTEN=0.0.0.0:8085 \
    MIMAMORI_DATA_DIR=/data

EXPOSE 8085

# Exec form: distroless has no shell. Docker only marks the container unhealthy; a stuck
# scheduler also makes the process exit, so that the restart policy applies.
HEALTHCHECK --interval=30s --timeout=10s --start-period=30s --retries=3 \
    CMD ["/usr/local/bin/mimamori", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/mimamori"]
CMD ["serve"]
