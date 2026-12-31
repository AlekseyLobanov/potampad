SHELL := /bin/sh
.DEFAULT_GOAL := help
GO ?= go
GOLANGCI_LINT ?= golangci-lint
PYTHON ?= python3
PRE_COMMIT ?= pre-commit

.PHONY: help bootstrap doctor hooks build run clean fmt fmt-check lint test coverage tidy tidy-check check

help:
	@printf '%s\n' \
		'bootstrap  Resolve/download Go modules (initial lock setup)' \
		'doctor     Check Go, golangci-lint and Python' \
		'hooks      Install the pre-commit hook (requires git and pre-commit)' \
		'build      Build bin/potampad' \
		'run        Run PotamPad (optional CONFIG=config.example.toml)' \
		'fmt        Apply gofumpt and goimports' \
		'fmt-check  Check formatting without modifying files' \
		'lint       Run the original golangci-lint configuration' \
		'test       Run race tests and write coverage.out' \
		'coverage   Require >=70% statement coverage in each Go package' \
		'check      Check format, lint, tests, coverage and build' \
		'tidy       Normalize go.mod and go.sum' \
		'tidy-check Check go.mod and go.sum without modifying files' \
		'clean      Remove generated binaries and coverage'

bootstrap: doctor
	$(GO) mod tidy
	$(GO) mod download

doctor:
	$(GO) version
	$(GOLANGCI_LINT) version
	$(PYTHON) --version

hooks:
	$(PRE_COMMIT) install --install-hooks

build:
	mkdir -p bin
	BACKEND_BUILD_HASH="$(BACKEND_BUILD_HASH)" sh scripts/build.sh $(GO) build \
		-mod=readonly $(if $(BUILD_TAGS),-tags=$(BUILD_TAGS)) -trimpath -o bin/potampad

run:
	@$(GO) run -mod=readonly ./cmd/potampad serve $(if $(CONFIG),--config "$(CONFIG)")

clean:
	rm -f bin/potampad coverage.out

fmt:
	$(GOLANGCI_LINT) fmt ./...

fmt-check:
	$(GOLANGCI_LINT) fmt --diff ./...

lint:
	$(GOLANGCI_LINT) run ./...

test:
	rm -f coverage.out
	$(GO) test -mod=readonly -race -covermode=atomic -coverprofile=coverage.out ./...
	$(GO) test -mod=readonly -race scripts/simulate-users.go scripts/simulate-users_test.go

coverage: test
	$(PYTHON) -m unittest discover -s scripts -p 'test_*.py'
	@packages=$$($(GO) list -mod=readonly ./...) && $(PYTHON) scripts/coverage.py coverage.out "$$packages"

tidy:
	$(GO) mod tidy

tidy-check:
	$(GO) mod tidy -diff

# The dependency audit is a separate target; a fresh template can be normalized
# once with make tidy after changing its module path or dependencies.
check: tidy-check fmt-check lint coverage build
