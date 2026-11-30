# Toise — Makefile
# Run `make help` (the default target) to list available targets.

BINARY       := toise-server
DEMO_BINARY  := toise-demo
PROBE_BINARY := toise-probe
BIN_DIR      := bin
CMD_PKG      := ./cmd/toise-server
DEMO_PKG     := ./cmd/toise-demo
PROBE_PKG    := ./cmd/toise-probe
COVERAGE    := coverage.out
COVERAGE_HTML := coverage.html

# Version stamped into the binaries. Defaults derive from git: on a tagged
# commit, VERSION is the tag verbatim — server tags are v-prefixed from v0.6.0
# (e.g. v0.6.0; 0.1.0-0.5.0 predate the prefix, see ADR 0027) — otherwise the
# short commit. `git describe` returns the v-prefixed tag and it is stamped
# as-is. Only server tags (v<digit>...) count: the SDK module's tags
# (pkg/emit/vX.Y.Z) are more recent and would otherwise become the version. Override with `make build VERSION=v0.6.0`.
VERSION     ?= $(shell git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo 0.0.0-unknown)
COMMIT      ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILT       ?= $(shell TZ=UTC git show -s --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ HEAD 2>/dev/null || echo unknown)
VERSION_PKG := github.com/toise-dev/toise/internal/version
LDFLAGS     := -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).Built=$(BUILT) -buildid=

# Compile the checks with the toolchain go.mod names, not the machine's Go,
# so a head that passes here also passes in CI (quality-kit).
QK_GOTOOLCHAIN := $(shell sh scripts/go-toolchain.sh)
# A make assignment beats the environment on purpose: an ambient
# GOTOOLCHAIN must not change what the checks compile with; a
# command-line override still wins.
# Exported too, so scripts/check-stamp.sh keys the stamp on the same toolchain.
export QK_GOTOOLCHAIN
ifneq ($(QK_GOTOOLCHAIN),)
export GOTOOLCHAIN := $(QK_GOTOOLCHAIN)
endif

.DEFAULT_GOAL := help

.PHONY: help build build-release test test-coverage bench lint qualite fmt tidy proto clean check hooks race-lock-test

help: ## Show this help
	@echo "Toise — available targets:"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
		| sort \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

build: ## Build the toise-server, toise-demo and toise-probe binaries into bin/
	@mkdir -p $(BIN_DIR)
	go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(CMD_PKG)
	go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(DEMO_BINARY) $(DEMO_PKG)
	go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(PROBE_BINARY) $(PROBE_PKG)

# Same flags as the release workflow and the image, so a delivered binary can be
# rebuilt byte for byte from its tag (same Go toolchain as go.mod):
#   make build-release GOOS=linux GOARCH=amd64
build-release: ## Build toise-server exactly as a release does, into bin/release/
	@mkdir -p $(BIN_DIR)/release
	CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-s -w $(LDFLAGS)" -o $(BIN_DIR)/release/$(BINARY) $(CMD_PKG)

# pkg/emit is a nested module (ADR 0027): ./... from the root does not reach
# it, so the SDK gets its own sub-invocation wherever the root runs ./...
test: ## Run all tests (root module + the pkg/emit SDK module)
	go test ./...
	cd pkg/emit && go test ./...

test-coverage: ## Run tests and produce an HTML coverage report
	go test -coverprofile=$(COVERAGE) ./...
	go tool cover -html=$(COVERAGE) -o $(COVERAGE_HTML)
	@echo "Coverage report written to $(COVERAGE_HTML)"

bench: ## Run all benchmarks
	go test -run '^$$' -bench=. -benchmem ./...

lint: ## Run golangci-lint (root module + the pkg/emit SDK module)
	golangci-lint run ./...
	cd pkg/emit && golangci-lint run ./...

# Report-only quality checks (secrets, workflows, advisories, licenses, import
# boundary, house Semgrep rules, diff coverage). Findings never fail the target;
# a missing or crashing tool does. Reports land in $(QUALITE_OUT).
QUALITE_OUT ?= $(BIN_DIR)/qualite
qualite: ## Run the report-only quality checks (gitleaks, actionlint, zizmor, osv, licenses, boundary, semgrep, diff coverage)
	@scripts/qualite.sh $(QUALITE_OUT)

fmt: ## Format the code (gofmt -s + goimports), leaving generated files alone
	@files=$$(find . -name '*.go' -not -path './.git/*' | xargs grep -L '^// Code generated .* DO NOT EDIT\.$$'); \
	gofmt -s -w $$files; \
	goimports -w -local github.com/toise-dev/toise $$files

tidy: ## Tidy go.mod / go.sum (both modules)
	go mod tidy
	cd pkg/emit && go mod tidy

proto: ## Generate Go code from proto/ definitions (requires buf)
	buf generate

clean: ## Remove build artifacts and coverage files
	rm -rf $(BIN_DIR) dist $(COVERAGE) $(COVERAGE_HTML)

# Both modules are checked (root and the nested pkg/emit SDK); the first failing
# step stops the run. The race step takes a machine-wide lock, see
# scripts/race-lock.sh.
check: ## Run vet, lint, govulncheck, gosec and the race tests on both modules
	go vet ./...
	cd pkg/emit && go vet ./...
	golangci-lint run ./...
	cd pkg/emit && golangci-lint run ./...
	govulncheck ./...
	cd pkg/emit && govulncheck ./...
	gosec -quiet -exclude-generated ./...
	cd pkg/emit && gosec -quiet -exclude-generated ./...
	sh scripts/race-lock.sh sh -c 'GOMAXPROCS=4 go test -race -p 2 ./... && cd pkg/emit && GOMAXPROCS=4 go test -race -p 2 ./...'
	@scripts/check-stamp.sh record

race-lock-test: ## Test the race lock script in a scratch lock directory
	sh tests/race-lock.sh scripts/race-lock.sh

hooks: ## Install the versioned git hooks (pre-push runs make check)
	git config core.hooksPath scripts/hooks
