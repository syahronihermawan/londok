BINARY  := londok
MODULE  := github.com/syahronihermawan/londok
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X $(MODULE)/internal/cli.version=$(VERSION)

.PHONY: all build test race vet fmt fmt-check lint staticcheck vulncheck run clean

all: lint test build

build:
	go build -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/londok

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

lint: fmt-check vet

# Run by CI (ADR-031) at their latest versions, without adding them to go.mod.
staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@latest ./...

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

# Example: make run ARGS="doctor --config configs/config.example.yaml"
run:
	go run -ldflags "$(LDFLAGS)" ./cmd/londok $(ARGS)

clean:
	rm -rf bin/ coverage.out
