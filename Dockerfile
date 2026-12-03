# syntax=docker/dockerfile:1

# Pinned to the Go toolchain dux-go requires (see go.mod).
FROM --platform=$BUILDPLATFORM golang:1.27 AS builder
WORKDIR /src

# Dependencies are vendored (vendor/modules.txt), so the build needs no module
# proxy and no CA traffic to fetch them.
COPY . .

ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -mod=vendor -trimpath -ldflags="-s -w" -o /out/dux-lyrics .

# distroless static ships CA certificates (needed for the https lyrics providers)
# and a non-root user; the binary is static so nothing else is required.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/dux-lyrics /dux-lyrics

# Only this directory is writable, and it holds nothing but the lyrics cache.
USER nonroot:nonroot
VOLUME ["/data"]
EXPOSE 8787

ENTRYPOINT ["/dux-lyrics"]
CMD ["-addr", "0.0.0.0:8787", "-cache-dir", "/data"]
