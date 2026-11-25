BINARY_NAME := nfx
SRC_DIR := src
BUILD_DIR := ./cmd/nfx
GO := go
TAGS ?=
LDFLAGS := -s -w
VERSION := $(shell [ -n "$$NFX_VERSION" ] && echo "$$NFX_VERSION" || (git describe --tags --exact-match 2>/dev/null || git describe --always --dirty 2>/dev/null || echo "dev"))
GIT_COMMIT ?= $(shell if [ -n "$$NFX_COMMIT" ]; then echo "$$NFX_COMMIT"; else git rev-parse --short HEAD 2>/dev/null || echo "unknown"; fi)
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILD_FLAGS := -X main.Version=$(VERSION) -X main.buildCommit=$(GIT_COMMIT) -X main.BuildTime=$(BUILD_TIME)
PREFIX ?= /usr/local
DESTDIR ?=

all: build

EDITION ?= supported

GO_TAGS := $(TAGS)
ifeq ($(EDITION),community)
GO_TAGS := $(if $(TAGS),$(TAGS) ,)community
endif

build:
	cd $(SRC_DIR) && CGO_ENABLED=0 $(GO) build -trimpath -mod=mod -tags "$(GO_TAGS)" -ldflags "$(BUILD_FLAGS)" -o ../$(BINARY_NAME) $(BUILD_DIR)

build-split:
	cd $(SRC_DIR) && CGO_ENABLED=0 $(GO) build -trimpath -mod=mod -tags "$(GO_TAGS) nfx_runtime" -ldflags "$(BUILD_FLAGS)" -o ../$(BINARY_NAME) $(BUILD_DIR)
	cd $(SRC_DIR) && CGO_ENABLED=0 $(GO) build -trimpath -mod=mod -tags "$(GO_TAGS)" -ldflags "$(BUILD_FLAGS)" -o ../$(BINARY_NAME)-admin $(BUILD_DIR)

build-community:
	$(MAKE) build EDITION=community

build-supported:
	$(MAKE) build EDITION=supported

build-release:
	cd $(SRC_DIR) && CGO_ENABLED=0 $(GO) build -trimpath -mod=mod -tags "$(GO_TAGS)" -ldflags "$(LDFLAGS) $(BUILD_FLAGS)" -o ../$(BINARY_NAME) $(BUILD_DIR)

build-all:
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -mod=mod -tags "$(GO_TAGS)" -ldflags "$(LDFLAGS) $(BUILD_FLAGS)" -o ../$(BINARY_NAME)_x86_64 $(BUILD_DIR)
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -mod=mod -tags "$(GO_TAGS)" -ldflags "$(LDFLAGS) $(BUILD_FLAGS)" -o ../$(BINARY_NAME)_aarch64 $(BUILD_DIR)

clean:
	rm -f $(BINARY_NAME) $(BINARY_NAME)_x86_64 $(BINARY_NAME)_aarch64

NFX_TEST_DIR ?= ../nfx-test

test:
	root=$$(pwd); trap 'find "$$root/src" -name "*_test.go" -delete 2>/dev/null || true' EXIT INT TERM; \
	if [ -d $(NFX_TEST_DIR)/unit-tests ]; then \
		rsync -a --include='*/' --include='*_test.go' --exclude='*' \
			$(NFX_TEST_DIR)/unit-tests/ src/; \
	fi; \
	cd $(SRC_DIR) && CGO_ENABLED=0 $(GO) test -count=1 -short -tags "$(TAGS)" ./...; \
	exit $$?

test-all: test

test-integration: build
	NFX_BIN=$(abspath $(BINARY_NAME)) bash $(NFX_TEST_DIR)/matrix/run-all.sh

vet:
	cd $(SRC_DIR) && CGO_ENABLED=0 $(GO) vet ./...

install:
	mkdir -p $(DESTDIR)$(PREFIX)/bin
	cp $(BINARY_NAME) $(DESTDIR)$(PREFIX)/bin/$(BINARY_NAME)

release: clean build-all
	@echo "Binaries built with version: $(VERSION) and ready for release: $(BINARY_NAME)_x86_64, $(BINARY_NAME)_aarch64"

version:
	@if [ -n "$(V)" ]; then \
		sed -i 's/^\([[:space:]]*version = "\)[^"$$][^"]*"/\1$(V)"/' flake.nix; \
		echo "version set to $(V): flake.nix"; \
	else \
		echo "flake.nix:  $$(grep -o 'version = "[^"$$][^"]*"' flake.nix | cut -d'"' -f2)"; \
		echo "git:        $$(git describe --tags --exact-match 2>/dev/null || git describe --always --dirty 2>/dev/null || echo dev)"; \
	fi

go-version-check:
	@floor="$(V)"; \
	if [ -n "$$floor" ]; then floor=$$(echo "$$floor" | cut -d. -f1,2); else floor=$$(grep -o '^go [0-9.]*' $(SRC_DIR)/go.mod | awk '{print $$2}'); fi; \
	[ -n "$$floor" ] || { echo "error: cannot determine Go floor (set V=x.y.z or fix $(SRC_DIR)/go.mod)"; exit 1; }; \
	fail=0; \
	got=$$(grep -o '^go [0-9.]*' $(SRC_DIR)/go.mod | awk '{print $$2}'); \
	[ "$$got" = "$$floor" ] || { echo "mismatch: $(SRC_DIR)/go.mod go=$$got, want $$floor"; fail=1; }; \
	got=$$(grep -o 'expectedGoVersion = "[^"]*"' flake.nix | cut -d'"' -f2); \
	[ "$$got" = "$$floor" ] || { echo "mismatch: flake.nix expectedGoVersion=$$got, want $$floor"; fail=1; }; \
	attr=$$(echo "$$floor" | tr . _); \
	grep -qF "final.go_$$attr" flake.nix || { echo "mismatch: flake.nix missing final.go_$$attr"; fail=1; }; \
	for f in .github/workflows/ci.yml .github/workflows/release.yml; do \
		[ -f "$$f" ] || continue; \
		got=$$(grep -o "GO_VERSION: '[^']*'" "$$f" | head -1 | cut -d"'" -f2 | cut -d. -f1,2); \
		[ -z "$$got" ] || [ "$$got" = "$$floor" ] || { echo "mismatch: $$f GO_VERSION floor=$$got, want $$floor"; fail=1; }; \
	done; \
	if [ "$$fail" != "0" ]; then echo "error: Go version pins disagree - run 'make go-version V=<x.y.z>'"; exit 1; fi; \
	echo "go pins agree on floor $$floor"

go-version:
	@if [ -n "$(V)" ]; then \
		echo "$(V)" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+$$' || { echo "error: V must be full X.Y.Z (got '$(V)')"; exit 1; }; \
		MAJMIN=$$(echo "$(V)" | cut -d. -f1,2); \
		ATTR=$$(echo "$$MAJMIN" | tr . _); \
		sed -i "s/expectedGoVersion = \"[^\"]*\"/expectedGoVersion = \"$$MAJMIN\"/" flake.nix; \
		sed -i "s/final\.go_[0-9_]*/final.go_$$ATTR/" flake.nix; \
		sed -i "s/GO_VERSION: '[^']*'/GO_VERSION: '$(V)'/" .github/workflows/ci.yml .github/workflows/release.yml; \
		sed -i "s/GoLang [0-9][0-9]*\.[0-9][0-9]*/GoLang $$MAJMIN/" README.md; \
		cd $(SRC_DIR) && $(GO) mod edit -go=$$MAJMIN; \
		echo "go $(V): go.mod (floor $$MAJMIN, nix lags upstream) + flake.nix + gha + README"; \
		$(MAKE) -f $(CURDIR)/Makefile --no-print-directory go-version-check; \
	else \
		echo "go.mod:     $$(grep -o '^go [0-9.]*' $(SRC_DIR)/go.mod)"; \
		echo "flake:      $$(grep -o 'expectedGoVersion = "[^"]*"' flake.nix) + $$(grep -o 'final\.go_[0-9_]*' flake.nix)"; \
		echo "gha ci:     $$(grep -o "GO_VERSION: '[^']*'" .github/workflows/ci.yml)"; \
		echo "gha release:$$(grep -o "GO_VERSION: '[^']*'" .github/workflows/release.yml)"; \
		echo "readme:     $$(grep -o 'GoLang [0-9.]*' README.md)"; \
	fi

check-release:
	@if git describe --tags --exact-match >/dev/null 2>&1; then \
		if git diff-index --quiet HEAD --; then \
			GIT_TAG=$$(git describe --tags --exact-match); \
			if grep -q "version = \"$$GIT_TAG\"" flake.nix; then \
				echo "Repository is clean and tagged. Tag $$GIT_TAG matches version in flake.nix. Ready for release."; \
			else \
				FLAKE_VERSION=$$(grep -o 'version = "[^"]*"' flake.nix | cut -d'"' -f2); \
				echo "Error: Git tag ($$GIT_TAG) does not match version in flake.nix ($$FLAKE_VERSION)"; \
				exit 1; \
			fi; \
		else \
			echo "Repository is tagged but has uncommitted changes. Please commit or stash changes before release."; \
			exit 1; \
		fi; \
	else \
		echo "Repository is not tagged. Please create a tag before release."; \
		exit 1; \
	fi

help:
	@echo "make build [TAGS=...] [EDITION=supported|community]  Build the binary"
	@echo "make build-community    Build pure AGPL core (excludes src/supported)"
	@echo "make build-supported    Build full binary (default, key-gated at runtime)"
	@echo "make build-release      Build the binary with version information"
	@echo "make build-all          Build linux amd64+arm64 binaries"
	@echo "make clean              Clean up build artifacts"
	@echo "make test               Run unit tests (private overlay from ../nfx-test)"
	@echo "make test-all           Run unit tests"
	@echo "make test-integration   Run integration matrix (private overlay)"
	@echo "make vet                Run go vet"
	@echo "make version [V=x]      Show app version, or set it (flake)"
	@echo "make go-version [V=x]   Show Go version, or set it (go.mod + flake + gha + README)"
	@echo "make go-version-check   Verify Go pins agree across go.mod, flake, and gha"
	@echo "make install            Install the binary locally"
	@echo "make release            Build and prepare for release"
	@echo "make check-release      Verify if the repository is tagged and clean"
	@echo "make help               Show this message"
