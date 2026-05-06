# syntax=docker/dockerfile:1.6
#
# Dedicated regression-test image for Gy-split. Runs the in-process subset
# of the suite defined in docs/02-regression-tests.md (#1, #3, #4, #5, #7,
# #8, #10). Tests #2 latency-budget, #6 failover, and #9 soak need a real
# OCI environment and are out of scope for this image.
#
# Build context is the repo root so the regression module can reach the
# proxy module via its `replace` directive (../container):
#
#     docker build -f regression/Dockerfile -t gy-split-regression:<sha> .
#
# Then to run the suite:
#
#     docker run --rm gy-split-regression:<sha>

FROM golang:1.22-alpine

WORKDIR /src
COPY container/ ./container/
COPY regression/ ./regression/

# Build the proxy binary: needed at test time by #7 fail-closed startup,
# which exec's it with broken env vars and asserts non-zero exit.
RUN cd container && \
    go mod tidy && \
    CGO_ENABLED=0 GOOS=linux go build \
        -trimpath -ldflags="-s -w" \
        -o /usr/local/bin/gy-tee ./cmd/tee

# Resolve the regression module's deps once at build time so test runs
# don't re-download.
RUN cd regression && go mod tidy

# Path the test #7 subprocess invocation looks up. Exporting it as an env
# var keeps the test source independent of the install path.
ENV GY_TEE_BIN=/usr/local/bin/gy-tee

WORKDIR /src/regression
ENTRYPOINT ["go", "test", "-v", "-count=1", "-timeout=180s", "./..."]
