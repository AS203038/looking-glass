SHELL          := /usr/bin/env bash
.SHELLFLAGS    := -eu -o pipefail -c
.DELETE_ON_ERROR:

GO             ?= go
PNPM           ?= pnpm
BUF            ?= buf
DOCKER         ?= docker

MODULE         := github.com/AS203038/looking-glass
ROOT_DIR       := $(abspath $(CURDIR))
WEBUI_DIR      := $(ROOT_DIR)/webui
PROTO_DIR      := $(ROOT_DIR)/protobuf
PROTO_STAMP    := $(PROTO_DIR)/buf-gen.stamp
PROTO_SRCS     := $(patsubst $(PROTO_DIR)/%,%,$(wildcard $(PROTO_DIR)/lookingglass/*/*.proto)) buf.gen.yaml buf.lock
PROTO_GEN_FILES := lookingglass/v0/lookingglass.pb.go lookingglass/v0/lookingglassconnect/lookingglass.connect.go lookingglass/v0/lookingglass_pb.ts versionintercept/annotations/v1/annotations_pb.ts
SERVER_DIR     := $(ROOT_DIR)/cmd/server
CLI_DIR        := $(ROOT_DIR)/cmd/cli
DIST_DIR       := $(SERVER_DIR)/dist

SERVER_BIN     := $(ROOT_DIR)/looking-glass
CLI_BIN        := $(ROOT_DIR)/lg-cli

VERSION        ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "untracked")
VERSION        := $(VERSION)

GOTOOLCHAIN    ?= auto
export GOTOOLCHAIN

GOFLAGS        ?=
GO_BUILD_FLAGS ?= -trimpath
GO_LDFLAGS     ?= -s -w
GO_LDFLAGS_SERVER := $(GO_LDFLAGS) -X $(MODULE)/pkg/utils.release=$(VERSION)
GO_LDFLAGS_CLI    := $(GO_LDFLAGS) -X main.Version=$(VERSION)

FUZZTIME       ?= 250000x
ARGS           ?=
COVERAGE_FILE  ?= coverage.out

IMAGE_NAME     ?= looking-glass
IMAGE_TAG      ?= $(VERSION)
DOCKER_PLATFORM ?=
DOCKER_ARGS    ?=
CONFIG_FILE    ?= $(ROOT_DIR)/config.yaml
PORT           ?= 8080
BUF_BREAKING_AGAINST ?= .git\#branch=next,subdir=protobuf
BUF_PUSH_ARGS  ?=

ifeq ($(or $(NO_COLOR),$(filter dumb,$(TERM))),)
CYAN  := \033[36m
BOLD  := \033[1m
RESET := \033[0m
else
CYAN  :=
BOLD  :=
RESET :=
endif

define _with_gobin
gobin="$$($(GO) env GOBIN 2>/dev/null || true)"; \
gopath="$$($(GO) env GOPATH 2>/dev/null || true)"; \
[ -n "$$gobin" ] && PATH="$$gobin:$$PATH"; \
[ -n "$$gopath" ] && PATH="$$gopath/bin:$$PATH"; \
export PATH
endef

.DEFAULT_GOAL := help
.PHONY: help
help: ## Show this help message
	@printf "$(BOLD)Looking Glass - Makefile$(RESET)\n\n"
	@printf "Usage:\n  make $(CYAN)<target>$(RESET)\n"
	@awk 'BEGIN {FS = ":.*## "} \
		/^##@/ { printf "\n$(BOLD)%s$(RESET)\n", substr($$0, 5); next } \
		/^[a-zA-Z0-9_.-]+:.*## / { printf "  $(CYAN)%-22s$(RESET) %s\n", $$1, $$2 }' $(MAKEFILE_LIST)
	@printf "\n$(BOLD)Useful variables$(RESET)\n"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "VERSION" "Version string baked into binaries (default: $(VERSION))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "FUZZTIME" "Go fuzz budget per target (default: $(FUZZTIME))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "GOFLAGS" "Extra flags passed to go build (default: '$(GOFLAGS)')"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "GO_LDFLAGS" "Base -ldflags for Go binaries (default: '$(GO_LDFLAGS)')"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "IMAGE_NAME" "Docker image name (default: $(IMAGE_NAME))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "IMAGE_TAG" "Docker image tag (default: $(IMAGE_TAG))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "DOCKER_PLATFORM" "Optional Docker build platform (e.g. linux/arm64)"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "DOCKER_ARGS" "Extra flags passed to docker run (e.g. DOCKER_ARGS=\"-v /host:/ctr:ro\")"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "CONFIG_FILE" "Config file mounted by docker-run (default: $(CONFIG_FILE))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "PORT" "Host port mapped by docker-run (default: $(PORT))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "BUF_BREAKING_AGAINST" "Baseline ref for proto-breaking (default: $(BUF_BREAKING_AGAINST))"
	@printf "  $(CYAN)%-22s$(RESET) %s\n" "BUF_PUSH_ARGS" "Extra flags passed to buf push by proto-push (default: '$(BUF_PUSH_ARGS)')"

.PHONY: version
version: ## Print computed version
	@echo "$(VERSION)"

##@ Dependencies & Codegen

.PHONY: install
install: install-go install-webui install-tools ## Install all dependencies

.PHONY: install-go
install-go: ## Download Go module dependencies
	@printf "$(BOLD)>> Installing Go dependencies$(RESET)\n"
	$(GO) mod download

.PHONY: install-webui
install-webui: ## Install webui and protobuf npm/pnpm dependencies
	@printf "$(BOLD)>> Installing pnpm workspace dependencies$(RESET)\n"
	$(PNPM) install --frozen-lockfile

.PHONY: ensure-webui
ensure-webui:
	@if [ ! -d "$(WEBUI_DIR)/node_modules" ] || [ ! -d "$(PROTO_DIR)/node_modules" ]; then \
		$(MAKE) --no-print-directory install-webui; \
	fi

.PHONY: install-proto
install-proto: install-webui ## Install protobuf workspace dependencies (via root pnpm workspace)

.PHONY: install-tools
install-tools: ## Install developer CLI tools (buf)
	@printf "$(BOLD)>> Installing developer tools$(RESET)\n"
	$(GO) install github.com/bufbuild/buf/cmd/buf@latest

.PHONY: ensure-buf
ensure-buf:
	@$(_with_gobin); \
	if ! command -v "$(BUF)" >/dev/null 2>&1; then \
		$(MAKE) --no-print-directory install-tools; \
	fi

.PHONY: generate
generate: proto ## Run all code generation

.PHONY: proto
proto: ensure-buf ## Generate Go and TypeScript code from .proto files
	@printf "$(BOLD)>> Generating protobuf code$(RESET)\n"
	@$(_with_gobin); \
	cd "$(PROTO_DIR)" && "$(BUF)" generate && touch "$(PROTO_STAMP)"

.PHONY: ensure-proto
ensure-proto:
	@cd "$(PROTO_DIR)" && { \
		regen=0; \
		for out in $(PROTO_GEN_FILES); do \
			if [ ! -f "$$out" ]; then \
				regen=1; \
				break; \
			fi; \
		done; \
		if [ "$$regen" -eq 0 ]; then \
			if [ -f "$(notdir $(PROTO_STAMP))" ]; then \
				for src in $(PROTO_SRCS); do \
					if [ "$$src" -nt "$(notdir $(PROTO_STAMP))" ]; then \
						regen=1; \
						break; \
					fi; \
				done; \
			else \
				for src in $(PROTO_SRCS); do \
					newer_than_all=1; \
					for out in $(PROTO_GEN_FILES); do \
						if [ ! "$$src" -nt "$$out" ]; then \
							newer_than_all=0; \
							break; \
						fi; \
					done; \
					if [ "$$newer_than_all" -eq 1 ]; then \
						regen=1; \
						break; \
					fi; \
				done; \
			fi; \
		fi; \
		if [ "$$regen" -eq 1 ]; then \
			$(MAKE) --no-print-directory -C "$(ROOT_DIR)" generate; \
		fi; \
	}

.PHONY: proto-lint
proto-lint: ensure-buf ## Lint .proto files
	@$(_with_gobin); \
	cd "$(PROTO_DIR)" && "$(BUF)" lint

.PHONY: proto-format
proto-format: ensure-buf ## Format .proto files in place
	@$(_with_gobin); \
	cd "$(PROTO_DIR)" && "$(BUF)" format -w

.PHONY: proto-breaking
proto-breaking: ensure-buf ## Check .proto files for breaking changes against BUF_BREAKING_AGAINST
	@$(_with_gobin); \
	cd "$(ROOT_DIR)" && "$(BUF)" breaking protobuf --against "$(BUF_BREAKING_AGAINST)"

.PHONY: proto-push
proto-push: ensure-buf ## Push protobuf module to buf.build (pass extra flags via BUF_PUSH_ARGS="...")
	@$(_with_gobin); \
	cd "$(PROTO_DIR)" && "$(BUF)" push $(BUF_PUSH_ARGS)

.PHONY: tidy
tidy: ensure-proto ## Run go mod tidy
	$(GO) mod tidy

##@ Build & Run

.PHONY: ensure-dist
ensure-dist:
	@mkdir -p "$(DIST_DIR)"
	@if [ -z "$$(ls -A "$(DIST_DIR)")" ]; then touch "$(DIST_DIR)/.gitkeep"; fi

.PHONY: build-webui
build-webui: ensure-webui ensure-proto ## Build the webui (output goes to cmd/server/dist)
	@printf "$(BOLD)>> Building webui$(RESET)\n"
	$(PNPM) --dir "$(WEBUI_DIR)" run build

.PHONY: build-server
build-server: ensure-proto ensure-dist ## Build the server binary (requires webui build)
	@printf "$(BOLD)>> Building server binary$(RESET)\n"
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) $(GOFLAGS) \
		-ldflags="$(GO_LDFLAGS_SERVER)" \
		-o "$(SERVER_BIN)" ./cmd/server

.PHONY: build-cli
build-cli: ensure-proto ## Build the lg-cli binary
	@printf "$(BOLD)>> Building lg-cli$(RESET)\n"
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) $(GOFLAGS) \
		-ldflags="$(GO_LDFLAGS_CLI)" \
		-o "$(CLI_BIN)" ./cmd/cli

.PHONY: build
build: build-webui ## Build webui + server + cli (production artifact)
	@$(MAKE) --no-print-directory build-server build-cli

.PHONY: all
all: install generate build ## Install deps, generate code, and build everything

.PHONY: run
run: build ## Build everything and run the resulting binary
	"$(SERVER_BIN)"

##@ Development

.PHONY: dev-webui
dev-webui: ensure-webui ensure-proto ## Run the SvelteKit dev server (hot reload)
	@printf "$(BOLD)>> Starting webui dev server$(RESET)\n"
	$(PNPM) --dir "$(WEBUI_DIR)" run dev

.PHONY: preview-webui
preview-webui: ensure-webui ## Preview the production webui build
	$(PNPM) --dir "$(WEBUI_DIR)" run preview

.PHONY: dev-server
dev-server: ensure-proto ensure-dist ## Run the server from sources (without embedded UI)
	@printf "$(BOLD)>> Running server$(RESET)\n"
	$(GO) run ./cmd/server

.PHONY: dev-cli
dev-cli: ensure-proto ## Run the CLI from sources (pass args via ARGS="...")
	$(GO) run ./cmd/cli $(ARGS)

##@ Quality & Tests

.PHONY: fmt
fmt: fmt-go format-webui proto-format ## Format all sources

.PHONY: fmt-go
fmt-go: ## Run gofmt on Go sources
	gofmt -s -w cmd pkg

.PHONY: format-webui
format-webui: ensure-webui ## Format webui sources with prettier
	$(PNPM) --dir "$(WEBUI_DIR)" run format

.PHONY: fmt-check
fmt-check: fmt-check-go fmt-check-proto ## Check formatting across Go and protobuf sources

.PHONY: fmt-check-go
fmt-check-go: ## Check Go source formatting without modifying files
	@unformatted="$$(gofmt -s -l cmd pkg)"; \
	if [ -n "$$unformatted" ]; then \
		printf "Unformatted Go files (run 'make fmt'):\n%s\n" "$$unformatted" >&2; \
		exit 1; \
	fi

.PHONY: fmt-check-proto
fmt-check-proto: ensure-buf ## Check .proto formatting without modifying files
	@$(_with_gobin); \
	cd "$(PROTO_DIR)" && "$(BUF)" format -d --exit-code

.PHONY: lint
lint: lint-go lint-webui check-webui proto-lint ## Run all linters and type checks

.PHONY: lint-go
lint-go: ensure-proto ensure-dist ## Run go vet
	$(GO) vet ./...

.PHONY: lint-webui
lint-webui: ensure-webui ensure-proto ## Run prettier + eslint checks
	$(PNPM) --dir "$(WEBUI_DIR)" run lint

.PHONY: check-webui
check-webui: ensure-webui ensure-proto ## Run svelte-check / typescript type checks
	$(PNPM) --dir "$(WEBUI_DIR)" run check

.PHONY: test
test: test-go test-fuzz test-webui ## Run all tests (including fuzz tests and webui tests)

.PHONY: test-go
test-go: ensure-proto ensure-dist ## Run Go standard tests with the race detector
	@printf "$(BOLD)>> Running Go standard tests$(RESET)\n"
	CGO_ENABLED=1 $(GO) test -race ./...

.PHONY: test-fuzz
test-fuzz: ensure-proto ensure-dist ## Run all Go fuzz tests sequentially
	@printf "$(BOLD)>> Running Go fuzzers (fuzztime=$(FUZZTIME))$(RESET)\n"
	@pkgs="$$($(GO) list ./...)"; \
	for pkg in $$pkgs; do \
		out="$$($(GO) test -list='^Fuzz' "$$pkg")"; \
		fuzzers="$$(printf '%s\n' "$$out" | grep '^Fuzz' || true)"; \
		for fuzz in $$fuzzers; do \
			printf "$(CYAN)Fuzzing $$fuzz in $$pkg...$(RESET)\n"; \
			$(GO) test -run='^$$' -fuzz="^$$fuzz$$" -fuzztime="$(FUZZTIME)" "$$pkg" || exit 1; \
		done; \
	done

.PHONY: test-cover
test-cover: ensure-proto ensure-dist ## Run Go tests with coverage
	@printf "$(BOLD)>> Running Go tests with coverage$(RESET)\n"
	$(GO) test -covermode=atomic -coverprofile="$(COVERAGE_FILE)" ./...
	@$(GO) tool cover -func="$(COVERAGE_FILE)" | tail -n 1

.PHONY: test-webui
test-webui: ensure-webui ensure-proto ## Run webui component tests with vitest
	$(PNPM) --dir "$(WEBUI_DIR)" run test

.PHONY: check
check: fmt-check lint test ## Run all checks (fmt-check + lint + tests)

##@ Docker

.PHONY: docker-build
docker-build: ## Build the Docker image
	@printf "$(BOLD)>> Building Docker image $(IMAGE_NAME):$(IMAGE_TAG)$(RESET)\n"
	@args=(--build-arg "VERSION=$(VERSION)" -t "$(IMAGE_NAME):$(IMAGE_TAG)"); \
	if [ "$(IMAGE_TAG)" != "latest" ]; then \
		args+=(-t "$(IMAGE_NAME):latest"); \
	fi; \
	if [ -n "$(DOCKER_PLATFORM)" ]; then \
		args+=(--platform "$(DOCKER_PLATFORM)"); \
	fi; \
	DOCKER_BUILDKIT=1 $(DOCKER) build "$${args[@]}" "$(ROOT_DIR)"

.PHONY: docker-run
docker-run: ## Run the Docker image (requires CONFIG_FILE, default ./config.yaml; pass extra flags via DOCKER_ARGS="...")
	@if [ ! -f "$(CONFIG_FILE)" ]; then \
		printf "Error: config file not found: %s\n" "$(CONFIG_FILE)" >&2; \
		printf "Copy example.config.yaml to config.yaml or pass CONFIG_FILE=/path/to/config.yaml\n" >&2; \
		exit 1; \
	fi
	$(DOCKER) run --rm -it \
		--read-only \
		--cap-drop=ALL \
		--security-opt=no-new-privileges:true \
		-p "$(PORT):8080" \
		-p 11019:11019 \
		-p 9090:9090 \
		-v "$(CONFIG_FILE):/config.yaml:ro" \
		$(DOCKER_ARGS) $(ARGS) \
		"$(IMAGE_NAME):$(IMAGE_TAG)"

##@ Cleanup

.PHONY: clean
clean: ## Remove build artifacts (binaries, coverage, webui dist)
	@printf "$(BOLD)>> Cleaning build artifacts$(RESET)\n"
	rm -f "$(SERVER_BIN)" "$(CLI_BIN)" "$(COVERAGE_FILE)" "$(WEBUI_DIR)"/vite.config.*.timestamp-*
	rm -rf "$(DIST_DIR)" "$(WEBUI_DIR)/.svelte-kit" "$(WEBUI_DIR)/build" "$(WEBUI_DIR)/package"

.PHONY: clean-proto
clean-proto: ## Remove generated protobuf code and stamp file
	@printf "$(BOLD)>> Cleaning generated protobuf code$(RESET)\n"
	rm -f "$(PROTO_STAMP)" $(foreach f,$(PROTO_GEN_FILES),"$(PROTO_DIR)/$(f)")
	@if [ -d "$(PROTO_DIR)" ]; then \
		find "$(PROTO_DIR)" -path "$(PROTO_DIR)/node_modules" -prune -o \
			-type f \( -name '*.pb.go' -o -name '*.connect.go' -o -name '*_pb.ts' -o -name '*_connect.ts' \) \
			-exec rm -f {} +; \
		for d in "$(PROTO_DIR)"/*/; do \
			[ -d "$$d" ] || continue; \
			if [ "$$d" = "$(PROTO_DIR)/node_modules/" ]; then continue; fi; \
			find "$$d" -depth -type d -empty -delete; \
		done; \
	fi

.PHONY: distclean
distclean: clean clean-proto ## Remove build artifacts, generated protobuf code, and installed dependencies
	@printf "$(BOLD)>> Removing installed dependencies$(RESET)\n"
	rm -rf "$(ROOT_DIR)/.pnpm-store" \
		"$(ROOT_DIR)/node_modules" \
		"$(WEBUI_DIR)/node_modules" \
		"$(PROTO_DIR)/node_modules"
