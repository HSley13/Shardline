# Multi-arch image (linux/amd64, linux/arm64). Go cross-compiles on the build
# platform, so building the arm64 image needs no emulation for the compile step.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/shardline ./cmd/shardline

# Alpine rather than distroless so `docker exec ... stress-ng` works for the
# realistic CPU-contention variant of the demo (docker exec ... stress-ng).
FROM alpine:3.22
RUN apk add --no-cache stress-ng
COPY --from=build /out/shardline /usr/local/bin/shardline
WORKDIR /app
EXPOSE 50051 8080
ENTRYPOINT ["shardline"]
