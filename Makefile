SHELL := /bin/sh

BIN := bin/tomovee
PKG := ./cmd/tomovee

# Version embedded into the binary. Release builds get the release tag (e.g.
# 0.2.0); a git snapshot gets "<last released tag>-<commits since>-g<short sha>"
# (plus -dirty when the tree has uncommitted changes). Override with
# `make VERSION=x.y.z build`.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//' || echo unknown)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build cross frontend test vet fmt fmt-check clean version run install-cypress e2e coverage

all: build

# The SPA lives in the generated, gitignored internal/webui/dist and is
# embedded by go:embed, so every binary build needs a fresh frontend first.
build: frontend
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) $(PKG)

# Cross-compiled static binaries for the release architectures. SQLite is
# pure-Go, so CGO stays off and each binary is fully static. The names mirror
# the release artifacts: bin/tomovee-linux-<goarch>.
CROSS_ARCHES := riscv64 arm64

cross: frontend
	@for arch in $(CROSS_ARCHES); do \
		echo "building bin/tomovee-linux-$$arch"; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch \
			go build -trimpath -ldflags "$(LDFLAGS)" \
			-o bin/tomovee-linux-$$arch $(PKG) || exit 1; \
	done

version:
	@echo $(VERSION)

# Rebuild the embedded Svelte SPA (requires Node.js and npm).
frontend:
	cd internal/webui && npm ci && npm run build

# Cypress is only needed for the e2e specs, so it is installed on demand rather
# than as part of the frontend build. --ignore-scripts keeps npm 11.16+/12 from
# blocking the postinstall; npx cypress install then places the binary in the
# cache explicitly on every npm version.
CYPRESS_VERSION ?= ^16.7.0
install-cypress:
	cd internal/webui && npm install --no-save --ignore-scripts 'cypress@$(CYPRESS_VERSION)' && npx --no-install cypress install

# End-to-end tests for the web UI. Requires Node.js, the Cypress browser
# dependencies (Xvfb on headless machines), and a freshly built binary; runs
# the mocked-API rendering specs and then the real-binary smoke specs.
e2e: build install-cypress
	cd internal/webui && npm run e2e:mocked && npm run e2e:smoke

# Instrumented binary and coverage scratch dirs. GOCOVERDIR flushes counter
# data when the daemon shuts down gracefully (SIGTERM) at the end of the smoke
# run, so the real-binary e2e specs contribute to the report.
BIN_CVR := bin/tomovee-cov
COVER_DIR := tmp/coverage

coverage: $(BIN_CVR) install-cypress
	rm -rf $(COVER_DIR) coverage.out
	mkdir -p $(COVER_DIR)/unit $(COVER_DIR)/e2e $(COVER_DIR)/merged
	go test -cover ./... -args -test.gocoverdir=$(abspath $(COVER_DIR)/unit)
	cd internal/webui && GOCOVERDIR=$(abspath $(COVER_DIR)/e2e) TOMOVEE_BIN=$(abspath $(BIN_CVR)) npm run e2e:smoke
	go tool covdata merge -i=$(abspath $(COVER_DIR)/unit),$(abspath $(COVER_DIR)/e2e) -o=$(abspath $(COVER_DIR)/merged)
	go tool covdata textfmt -i=$(abspath $(COVER_DIR)/merged) -o=coverage.out
	rm -rf $(COVER_DIR)

$(BIN_CVR): frontend
	go build -cover -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_CVR) $(PKG)

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w ./cmd ./internal

fmt-check:
	@files=$$(gofmt -l ./cmd ./internal); \
	if [ -n "$$files" ]; then \
		echo "gofmt needed on:"; echo "$$files"; exit 1; \
	fi

clean:
	rm -rf bin

run: build
	$(BIN) serve
