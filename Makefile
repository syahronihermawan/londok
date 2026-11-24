BINARY  := devdock
MODULE  := github.com/helloEmsah/devdock
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X $(MODULE)/internal/cli.version=$(VERSION)

.PHONY: all build test race vet fmt fmt-check lint run clean

all: lint test build

build:
	go build -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/devdock

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

# Fails when any file needs formatting.
fmt-check:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# No third-party linter is used yet; see docs/DEVELOPMENT_GUIDE.md.
lint: fmt-check vet

# Example: make run ARGS="doctor --config configs/config.example.yaml"
run:
	go run -ldflags "$(LDFLAGS)" ./cmd/devdock $(ARGS)

clean:
	rm -rf bin/ coverage.out
