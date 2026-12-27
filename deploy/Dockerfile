# Image for a deployed host. deploy.sh cross-compiles shardline on your
# machine and copies it here, so the host builds this in seconds without a Go
# toolchain. stress-ng is included for the realistic CPU-contention demo.
FROM alpine:3.22
RUN apk add --no-cache stress-ng
COPY shardline /usr/local/bin/shardline
WORKDIR /app
ENTRYPOINT ["shardline"]
