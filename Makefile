BIN      := bin/shardline
PKG      := ./cmd/shardline
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.version=$(VERSION)
PLATFORMS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64
GOBIN    := $(shell go env GOPATH)/bin

.PHONY: all build test run proto dist docker image-tar clean

all: build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) $(PKG)

test:
	go test -race ./...

run: build
	$(BIN) local

# Only needed after editing proto/shardline.proto; the generated code is committed.
proto:
	PATH="$(GOBIN):$$PATH" protoc -I proto \
		--go_out=internal/pb --go_opt=paths=source_relative \
		--go-grpc_out=internal/pb --go-grpc_opt=paths=source_relative \
		proto/shardline.proto

dist:
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "building dist/shardline_$${os}_$${arch}$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' \
			-o dist/shardline_$${os}_$${arch}$$ext $(PKG) || exit 1; \
	done
	@cd dist && shasum -a 256 shardline_* > SHA256SUMS

docker:
	docker build -t shardline:local .

# Offline fallback for the hand-in: one image tarball per architecture, tagged
# the way docker-compose.yml expects (./shardline.sh --offline loads it).
image-tar:
	@for a in amd64 arm64; do \
		docker buildx build --platform linux/$$a --build-arg VERSION=$(VERSION) \
			-t ghcr.io/hsley13/shardline:$(patsubst v%,%,$(VERSION)) \
			-o type=docker,dest=shardline-image-$$a.tar . || exit 1; \
	done

clean:
	rm -rf bin dist
