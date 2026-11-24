# Local builds. Releases are built by GoReleaser in GitHub Actions; see
# .goreleaser.yaml and .github/workflows/release.yml.

VERSION    ?= $(shell git describe --tags --match 'v*' --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
VERSION_PKG = github.com/chainstack/cli/internal/version
LDFLAGS     = -s -w -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).BuildDate=$(BUILD_DATE)

# The command reference: one MDX page per command, for the docs site.
DOCS_OUT  ?= dist/docs
DOCS_BASE ?= reference/cli

.PHONY: build test lint docs snapshot clean

# Build chainstack for this platform into bin/.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/chainstack ./cmd/chainstack

test:
	go vet ./...
	go test -race ./...

lint:
	golangci-lint run ./...

# Write the command reference, from the --help text, as MDX pages and nav.json
# to DOCS_OUT, linked as if at DOCS_BASE on the docs site. Run on a release tag.
docs:
	go run -ldflags "$(LDFLAGS)" ./cmd/chainstack/gendocs -out $(abspath $(DOCS_OUT)) -base $(DOCS_BASE)

# Build every release archive locally, without publishing anything.
snapshot:
	goreleaser release --snapshot --clean

clean:
	rm -rf bin dist
