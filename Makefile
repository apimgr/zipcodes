# Project identity comes from IDEA.md, then the git remote, then the checkout path.
PROJECT_NAME := $(shell sed -n 's/^project_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
REMOTE_PATH := $(shell git remote get-url origin 2>/dev/null | sed -E 's|^[^:]+://[^/]+/||; s|^[^@]+@[^:]+:||; s|\.git$$||')
ifeq ($(PROJECT_NAME),)
PROJECT_NAME := $(shell if [ -n "$(REMOTE_PATH)" ]; then basename "$(REMOTE_PATH)"; else basename "$(CURDIR)"; fi)
endif

PROJECT_ORG := $(shell sed -n 's/^project_org:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(PROJECT_ORG),)
PROJECT_ORG := $(shell if [ -n "$(REMOTE_PATH)" ]; then basename "$$(dirname "$(REMOTE_PATH)")"; else basename "$$(dirname "$(CURDIR)")"; fi)
endif

# INTERNAL_NAME is the stable identity in IDEA.md, falling back to PROJECT_NAME.
INTERNAL_NAME := $(shell sed -n 's/^internal_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(INTERNAL_NAME),)
INTERNAL_NAME := $(PROJECT_NAME)
endif

# Local builds use an explicit VERSION override, then release.txt, then the devel commit id.
VERSION ?= $(shell v=; [ -r release.txt ] && v=$$(tr -d '[:space:]' < release.txt); if [ -n "$$v" ]; then echo "$$v"; else git rev-parse --short=7 HEAD 2>/dev/null || echo devel; fi)

# Keep local caches and build outputs under one stable project temp root.
TMP_ROOT ?= $(if $(TMPDIR),$(TMPDIR),$(HOME)/.local/tmp)
PROJECT_TMP_DIR ?= $(TMP_ROOT)/$(PROJECT_ORG)/$(INTERNAL_NAME)
GO_CACHE ?= $(PROJECT_TMP_DIR)/go/mod
GO_BUILD ?= $(PROJECT_TMP_DIR)/go/build
BINDIR = $(PROJECT_TMP_DIR)/go/bin
RELDIR = $(PROJECT_TMP_DIR)/go/release
export PROJECT_NAME PROJECT_ORG INTERNAL_NAME PROJECT_TMP_DIR GO_CACHE GO_BUILD

# BUILD_EPOCH is the captured build time; BUILD_DATE is only for OCI labels.
BUILD_EPOCH := $(shell date -u +%s)
BUILD_DATE := $(shell date -u -d @$(BUILD_EPOCH) +"%Y-%m-%dT%H:%M:%SZ")
COMMIT_ID := $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo N/A)

# The official site is unset unless the user supplied site.txt or OFFICIAL_SITE.
OFFICIAL_SITE := $(shell [ -f site.txt ] && cat site.txt || echo "$${OFFICIAL_SITE:-}")

# Linker flags for production binaries.
LDFLAGS := -s -w \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'

# Debug binaries retain symbols and DWARF while embedding the same build metadata.
DEBUG_LDFLAGS := \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
CLI_LDFLAGS := -s -w \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_CLI_LDFLAGS := \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_GCFLAGS := all=-N -l

PLATFORMS ?= linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64,windows/arm64,freebsd/amd64,freebsd/arm64
REGISTRY ?= ghcr.io/$(PROJECT_ORG)/$(PROJECT_NAME)
PLATFORM_REPO_URL := $(shell sed -n 's/^repo:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
LICENSE := $(shell sed -n 's/^license:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
IMAGE_DESCRIPTION := US ZIP code lookup and geographic search API
DOCKER_MEM ?= 8g
DOCKER_CPUS ?= 2
DOCKER_CPU_SHARES ?= 256
DOCKER_TIMEOUT ?= 3600
INCUS_MODE ?= all
export DOCKER_MEM DOCKER_CPUS DOCKER_CPU_SHARES DOCKER_TIMEOUT

# Every one-shot Go container has a project-scoped name and is removed on exit.
GO_DOCKER_RUN := timeout -k 30 $(DOCKER_TIMEOUT) docker run --rm --no-healthcheck \
	--name $(PROJECT_NAME)-$$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8) \
	--memory=$(DOCKER_MEM) --cpus=$(DOCKER_CPUS) --cpu-shares=$(DOCKER_CPU_SHARES) \
	-v "$(CURDIR):/app:ro" \
	-v "$(PROJECT_TMP_DIR):$(PROJECT_TMP_DIR)" \
	-v "$(GO_CACHE):/usr/local/share/go/pkg/mod" \
	-v "$(GO_BUILD):/usr/local/share/go/cache" \
	-w /app -e PROJECT_TMP_DIR="$(PROJECT_TMP_DIR)" -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false
GO_DOCKER := $(GO_DOCKER_RUN) casjaysdev/go:latest

.DEFAULT_GOAL := help
.PHONY: build test release docker clean help

# Build debug server, client, and optional agent binaries for the local platform and all eight targets.
build: clean
	@mkdir -p "$(PROJECT_TMP_DIR)/runs" "$(BINDIR)" "$(GO_CACHE)" "$(GO_BUILD)"
	@echo "Building debug binaries, version $(VERSION)..."
	@$(GO_DOCKER_RUN) -e BUILD_LDFLAGS="$(DEBUG_LDFLAGS)" -e BUILD_CLI_LDFLAGS="$(DEBUG_CLI_LDFLAGS)" -e BUILD_GCFLAGS="$(DEBUG_GCFLAGS)" -e BUILD_GUI="$(BUILD_GUI)" casjaysdev/go:latest sh -c ' \
		set -e; \
		SOURCE_COPY=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-build-source-XXXXXX"); \
		trap '\''rm -rf "$$SOURCE_COPY"'\'' EXIT; \
		cp -a /app/. "$$SOURCE_COPY/"; \
		cd "$$SOURCE_COPY"; \
		go mod tidy; \
		go mod download; \
		go generate ./src/swagger; \
		echo "Building $(PROJECT_NAME) (local platform)..."; \
		GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME) ./src; \
		if [ -d src/client ]; then \
			GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_CLI_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-cli ./src/client; \
		fi; \
		if [ -d src/agent ]; then \
			GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-agent ./src/agent; \
		fi; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do \
			OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=".exe"; fi; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			if [ -d src/client ]; then \
				GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_CLI_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-cli-$$OS-$$ARCH$$EXT ./src/client; \
			fi; \
			if [ -d src/agent ]; then \
				GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-agent-$$OS-$$ARCH$$EXT ./src/agent; \
			fi; \
		done; \
		if [ "$$BUILD_GUI" = "1" ] && [ -d src/client/gui ]; then \
			for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do \
				OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
				if [ "$$OS" = windows ]; then EXT=".exe"; fi; \
				echo "Building optional GUI client $$OS/$$ARCH..."; \
				GOOS=$$OS GOARCH=$$ARCH go build -tags gui -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_CLI_LDFLAGS" -o $(BINDIR)/$(PROJECT_NAME)-cli-gui-$$OS-$$ARCH$$EXT ./src/client; \
			done; \
		fi'
	@echo "Debug build complete: $(BINDIR)/"

# Run quality gates and unit tests in the Go container, then the basic binary checks.
test:
ifeq ($(INCUS_TESTS),1)
	@./tests/incus.sh "$(INCUS_MODE)"
else
	@mkdir -p "$(PROJECT_TMP_DIR)/runs" "$(GO_CACHE)" "$(GO_BUILD)"
	@echo "Running toolchain, lint, vulnerability, and unit-test gates..."
	@$(GO_DOCKER) sh -c ' \
		set -e; \
		COVDIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); \
		trap "rm -rf \"$$COVDIR\"" EXIT; \
		go mod download; \
		go generate ./src/swagger; \
		go vet ./...; \
		staticcheck ./...; \
		GOMEMLIMIT=4GiB govulncheck ./...; \
		if ls scripts/*.sh tests/*.sh >/dev/null 2>&1; then shellcheck scripts/*.sh tests/*.sh && shfmt -d -i 2 -ci scripts/*.sh tests/*.sh; fi; \
		./scripts/verify-licenses.sh; \
		mkdir -p "$$COVDIR/data"; \
		TMPDIR="$$COVDIR" go test -v -cover ./... -args -test.gocoverdir="$$COVDIR/data"; \
		go tool covdata textfmt -i="$$COVDIR/data" -o="$$COVDIR/coverage.out"; \
		COVERAGE=$$(go tool cover -func="$$COVDIR/coverage.out" | awk "/^total:/ {gsub(\"%\", \"\", \$$3); print \$$3}"); \
		MINIMUM=$$(awk -F: "/^[[:space:]]*coverage_minimum:/ {value=\$$2+0; found=1} END {if (!found || value < 60) value=60; print value}" IDEA.md); \
		echo "Coverage: $$COVERAGE% (minimum $$MINIMUM%)"; \
		awk -v coverage="$$COVERAGE" -v minimum="$$MINIMUM" "BEGIN { if (coverage+0 < minimum+0) exit 1 }"; \
		echo "Unit and toolchain gates passed."'
	@echo "Running the basic server and client binary checks..."
	@./tests/run_tests.sh
endif

# Build stripped production binaries and metadata locally; never tag or publish.
release:
	@mkdir -p "$(PROJECT_TMP_DIR)/runs" "$(RELDIR)" "$(GO_CACHE)" "$(GO_BUILD)"
	@find "$(RELDIR)" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
	@echo "Building production binaries, version $(VERSION)..."
	@$(GO_DOCKER_RUN) -e BUILD_LDFLAGS="$(LDFLAGS)" -e BUILD_CLI_LDFLAGS="$(CLI_LDFLAGS)" casjaysdev/go:latest sh -c ' \
		set -e; \
		SOURCE_COPY=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-release-source-XXXXXX"); \
		trap '\''rm -rf "$$SOURCE_COPY"'\'' EXIT; \
		cp -a /app/. "$$SOURCE_COPY/"; \
		cd "$$SOURCE_COPY"; \
		go mod tidy; \
		go mod download; \
		go generate ./src/swagger; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do \
			OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=".exe"; fi; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_LDFLAGS" -o $(RELDIR)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			if [ -d src/client ]; then \
				GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_CLI_LDFLAGS" -o $(RELDIR)/$(PROJECT_NAME)-cli-$$OS-$$ARCH$$EXT ./src/client; \
			fi; \
			if [ -d src/agent ]; then \
				GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_LDFLAGS" -o $(RELDIR)/$(PROJECT_NAME)-agent-$$OS-$$ARCH$$EXT ./src/agent; \
			fi; \
		done'
	@printf '%s\n' "$(VERSION)" > "$(RELDIR)/version.txt"
	@tar --exclude='.git' --exclude='.github' --exclude='.gitea' --exclude='binaries' --exclude='releases' --exclude='*.tar.gz' -czf "$(RELDIR)/$(PROJECT_NAME)-$(VERSION)-source.tar.gz" .
	@cd "$(RELDIR)" && FILES="$$(ls)" && sha256sum $$FILES > sha256.txt && sha512sum $$FILES > sha512.txt
	@echo "Production build complete: $(RELDIR)/"

# Build and load one host-platform container image locally; CI/CD handles publishing.
docker:
	@docker buildx version >/dev/null 2>&1 || { echo "docker buildx is required" >&2; exit 1; }
	@docker buildx build --load -f docker/Dockerfile \
		--build-arg VERSION="$(VERSION)" \
		--build-arg BUILD_DATE="$(BUILD_DATE)" \
		--build-arg BUILD_EPOCH="$(BUILD_EPOCH)" \
		--build-arg COMMIT_ID="$(COMMIT_ID)" \
		--build-arg OFFICIAL_SITE="$(OFFICIAL_SITE)" \
		--label "maintainer=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.vendor=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.authors=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.title=$(PROJECT_NAME)" \
		--label "org.opencontainers.image.base.name=$(PROJECT_NAME)" \
		--label "org.opencontainers.image.description=$(PROJECT_NAME) - $(IMAGE_DESCRIPTION)" \
		--label "org.opencontainers.image.licenses=$(LICENSE)" \
		--label "org.opencontainers.image.created=$(BUILD_DATE)" \
		--label "org.opencontainers.image.version=$(VERSION)" \
		--label "org.opencontainers.image.schema-version=$(VERSION)" \
		--label "org.opencontainers.image.revision=$(COMMIT_ID)" \
		--label "org.opencontainers.image.url=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.source=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.documentation=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.vcs-type=Git" \
		--label "com.github.containers.toolbox=false" \
		--annotation "manifest:maintainer=$(PROJECT_ORG)" \
		--annotation "manifest:org.opencontainers.image.vendor=$(PROJECT_ORG)" \
		--annotation "manifest:org.opencontainers.image.authors=$(PROJECT_ORG)" \
		--annotation "manifest:org.opencontainers.image.title=$(PROJECT_NAME)" \
		--annotation "manifest:org.opencontainers.image.base.name=$(PROJECT_NAME)" \
		--annotation "manifest:org.opencontainers.image.description=$(PROJECT_NAME) - $(IMAGE_DESCRIPTION)" \
		--annotation "manifest:org.opencontainers.image.licenses=$(LICENSE)" \
		--annotation "manifest:org.opencontainers.image.created=$(BUILD_DATE)" \
		--annotation "manifest:org.opencontainers.image.version=$(VERSION)" \
		--annotation "manifest:org.opencontainers.image.schema-version=$(VERSION)" \
		--annotation "manifest:org.opencontainers.image.revision=$(COMMIT_ID)" \
		--annotation "manifest:org.opencontainers.image.url=$(PLATFORM_REPO_URL)" \
		--annotation "manifest:org.opencontainers.image.source=$(PLATFORM_REPO_URL)" \
		--annotation "manifest:org.opencontainers.image.documentation=$(PLATFORM_REPO_URL)" \
		--annotation "manifest:org.opencontainers.image.vcs-type=Git" \
		--annotation "manifest:com.github.containers.toolbox=false" \
		-t "$(REGISTRY):$(VERSION)" -t "$(REGISTRY):latest" .
	@sh ./tests/docker-image.sh "$(REGISTRY):$(VERSION)"
	@echo "Local image build complete: $(REGISTRY):$(VERSION)"

# Remove only the two build-output directories specified by the project contract.
clean:
	@rm -rf "$(BINDIR)" "$(RELDIR)"

# List the only supported Makefile targets; this is the default goal.
help:
	@echo "Targets:"
	@echo "  build    Debug binaries for all platforms to $(BINDIR)/"
	@echo "  test     Lint, vulnerability scan, unit tests, then the basic binary checks"
	@echo "  release  Production binaries, source archive, and checksums to $(RELDIR)/"
	@echo "  docker   Build and load the local host-platform image (no push)"
	@echo "  clean    Remove $(BINDIR)/ and $(RELDIR)/"
	@echo "  help     Show this list (default target)"
