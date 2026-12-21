GO ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PROTO_DIR := api/proto/v1
PROTO_FILES := $(wildcard $(PROTO_DIR)/*.proto)

.PHONY: all build run test test-race test-integration lint fmt vet vuln proto docker-build compose-up compose-down clean

all: fmt lint test-race build

build:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/layla ./cmd/layla

run:
	$(GO) run ./cmd/layla -config config.yaml

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

# Requires a working Docker daemon; tests are gated behind the integration build tag.
test-integration:
	$(GO) test -tags=integration -race ./test/integration/...

lint:
	golangci-lint run

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

vuln:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

# Requires protoc, protoc-gen-go, and protoc-gen-go-grpc on PATH.
proto:
	protoc \
		--go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		$(PROTO_FILES)

docker-build:
	docker build -f deploy/Dockerfile --build-arg VERSION=$(VERSION) -t layla:$(VERSION) .

compose-up:
	docker compose -f deploy/docker-compose.yml up --build

compose-down:
	docker compose -f deploy/docker-compose.yml down -v

clean:
	rm -rf bin dist coverage.out coverage.html
