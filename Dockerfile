# Stage 1: Build Golang binary
FROM golang:1.27.4-alpine3.24 AS build-stage

# Set the working directory inside the container
WORKDIR /app

# No dependency needs cgo, so the binaries are static and need neither a C
# toolchain here nor any library in the runtime image.
ENV CGO_ENABLED=0

# Copy the Go module files
COPY go.mod go.sum ./

# Download and install Go dependencies
RUN go mod download -x

# Copy the entire project to the container
COPY . .

# Build both binaries (the same as make build)
# These lines must keep the flags make build uses (LDFLAGS, GCFLAGS, BUILD_TAGS; empty today).
RUN go build -o bin/api ./cmd/api \
    && go build -o bin/migration ./cmd/migration

# The files that servers download, from the agent version in go.mod.
RUN apk add --no-cache bash && bash scripts/build-agent bin/agent

# Stage 2: Create a minimal image for the binary.
# Pin the Alpine release so rebuilding the same commit gives the same base.
FROM alpine:3.24.4

RUN apk add --no-cache tzdata \
    && addgroup -S app \
    && adduser -S -G app app
ENV TZ=Asia/Jakarta

# Set the working directory inside the container
WORKDIR /app

# Copy only the binaries from the build stage
COPY --from=build-stage /app/bin .

# Run as an unprivileged user; the app writes nothing to disk.
USER app

# 8080 is the API (BIND_PORT). 2112 is Prometheus metrics (METRICS_PORT):
# scrape it over the internal network and never route it through the proxy.
EXPOSE 8080 2112

# /health is a cheap liveness check that does not touch the database.
# busybox wget ships with Alpine, so no extra package is needed.
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD wget -qO /dev/null "http://127.0.0.1:${BIND_PORT:-8080}/health" || exit 1

# Command to run the executable
CMD ["./api"]
