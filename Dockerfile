# syntax=docker/dockerfile:1

# One image runs both the API (default) and the seed command:
#   docker run ... secure-statement-delivery            # API on :8080
#   docker run --entrypoint /usr/local/bin/seed ...     # migrate and seed demo data
#
# Fargate: build for the task's architecture, e.g.
#   docker buildx build --platform linux/amd64 -t secure-statement-delivery .

FROM --platform=$BUILDPLATFORM golang:1.27.1-bookworm AS build
ARG TARGETOS TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd ./cmd
COPY internal ./internal
# Static binaries (no cgo), cross-compiled for the target platform.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/api ./cmd/seed

# Distroless static: CA certificates and tzdata, no shell or package manager,
# runs as uid 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/api /out/seed /usr/local/bin/
USER nonroot:nonroot
ENV HTTP_ADDR=:8080 GIN_MODE=release
EXPOSE 8080

# Used by `docker run` and compose. ECS ignores it; the task definition sets
# the same command in its container healthCheck.
HEALTHCHECK --interval=10s --timeout=4s --start-period=20s --retries=3 \
    CMD ["/usr/local/bin/api", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/api"]
