# syntax=docker/dockerfile:1.6
#
# Multi-stage build for the Gy-tee proxy. Produces a static, distroless image
# pinned by digest at deploy time (per docs/01-gy-split.md).
#
# Build context is this directory (container/), which holds the Go module
# and all source. From the repo root:
#     docker build -t gy-tee:<sha> container/

FROM golang:1.22-alpine AS build
WORKDIR /src

COPY go.mod ./
COPY go.sum* ./
RUN go mod download || true

COPY . .
# go.sum may not be checked in on first run; tidy then build to keep this
# Dockerfile self-sufficient for cold builds.
RUN go mod tidy && \
    CGO_ENABLED=0 GOOS=linux go build \
        -trimpath -ldflags="-s -w" \
        -o /out/gy-tee ./cmd/tee

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/gy-tee /gy-tee
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/gy-tee"]
