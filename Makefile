VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
PKG     := github.com/sithija-jayasinghe/recoverproof/internal/version
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT)

.PHONY: build test check fmt fuzz clean dist

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/recoverproof ./cmd/recoverproof

test:
	go test -race ./...

check:
	go vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run ./...
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

fmt:
	gofmt -w .

# Runs every fuzz test for FUZZTIME each (go test only runs their seeds).
FUZZTIME ?= 30s
fuzz:
	./scripts/fuzz.sh $(FUZZTIME)

# Release archives and SHA256SUMS in dist/, e.g. make dist VERSION=v0.1.0
dist:
	./scripts/build-release.sh $(VERSION)

clean:
	rm -rf bin dist
