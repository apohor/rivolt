# syntax=docker/dockerfile:1.29@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# ---- web builder ----------------------------------------------------------
# Always run on the build host's native platform — the output is static
# assets (JS/CSS/HTML) so there's nothing arch-specific to produce.
FROM --platform=$BUILDPLATFORM node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web/ ./
# The build type-checks src/contract/fixtures.contract.ts, which imports the iOS fixtures (../../../ios from /web/src/contract).
COPY ios/RivoltTests/Fixtures/ /ios/RivoltTests/Fixtures/
# Vite writes to ../internal/web/dist (relative to /web), so mirror that path.
RUN mkdir -p /internal/web && npm run build

# ---- go builder -----------------------------------------------------------
# Also native — we cross-compile using GOOS/GOARCH from TARGET* args, which
# is dramatically faster than running `go build` under QEMU.
# Pinned to the exact Go in go.mod's `toolchain` line, so the weekly
# govulncheck scan checks the same standard library the image ships with.
# Bump both together: the official golang image sets GOTOOLCHAIN=local, so
# the `toolchain` line does not pull a newer Go here, and a Dockerfile left
# behind builds with an older standard library. .github/workflows/
# dockerfile-sync.yml fails when the two differ, and Renovate groups them.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ARG TARGETOS
ARG TARGETARCH
# VERSION is stamped into main.version via -ldflags -X. The workflow
# passes docker/metadata-action's {{version}} output; local builds can
# override with `docker build --build-arg VERSION=v0.1.0 .`. When not
# provided, the Go default ("dev") stays in place.
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
# Retry: the module proxy occasionally resets streams mid-download
# (stream error: INTERNAL_ERROR), which failed a main publish on 2026-10-16.
RUN --mount=type=cache,target=/go/pkg/mod \
    for i in 1 2 3; do go mod download && exit 0; echo "go mod download failed (attempt $i), retrying"; sleep $((i * 5)); done; exit 1
# Copy only what the Go build consumes so edits to docs, CI, compose
# files, or web sources don't invalidate the build cache.
COPY cmd/ ./cmd/
COPY internal/ ./internal/
# Overlay the built web assets produced in the `web` stage.
COPY --from=web /internal/web/dist ./internal/web/dist
ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/rivolt ./cmd/rivolt
# Pre-create a /data directory owned by distroless "nonroot" (uid 65532) so
# the named volume mounts it with the right ownership on first run.
RUN mkdir -p /out/data /out/web-carry && chown -R 65532:65532 /out/data

# ---- runtime -------------------------------------------------------------
# The digest is the multi-arch index the nonroot tag pointed at (uploaded 2026-10-23; the tag's newest upload, 2026-10-31, was under Renovate's 3 days): a moved tag
# cannot change what we ship. Renovate keeps it current (renovate.json, pinDigests on the dockerfile manager).
FROM gcr.io/distroless/static-debian13:nonroot@sha256:18f4cc26c9ffa7f20a359298be7deadac5c607c8e03a02b8119f1a5fc2f82c99
WORKDIR /app
COPY --from=build /out/rivolt /app/rivolt
# Empty here: the published image's build fills it (scripts/web-carry.sh); kept so the two images have the same shape.
COPY --from=build /out/web-carry /app/web-carry
COPY --from=build --chown=nonroot:nonroot /out/data /data
USER nonroot:nonroot
EXPOSE 8080
# SQLite cache lives here; mount as a volume in compose.
ENV DATA_DIR=/data
VOLUME ["/data"]
ENTRYPOINT ["/app/rivolt"]
