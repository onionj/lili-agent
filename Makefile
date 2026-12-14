OUTPUT_DIR := ./dist
version ?= $(shell git describe --tags --exact-match --match 'v[0-9]*' HEAD 2>/dev/null || echo dev)
release_pkg := github.com/onionj/lili-agent/internal/release
build_flags := -s -w -X $(release_pkg).Version=$(version)
BINARY_NAME := lili-agent
SWAG ?= swag

run: templates
	go run -ldflags="$(build_flags)" ./cmd serve

runtest: templates
	go test ./... -v

.PHONY: templates
templates:
	templ generate

testcover: templates
	go test ./... -coverprofile=coverage.out -coverpkg=./internal/...,./pkg/...,./cmd/...
	go tool cover -html=coverage.out
	@echo ""
	@echo "Coverage Summary:"
	@go tool cover -func=coverage.out | grep total:

cleantest:
	go clean -testcache 

swag-gen:
	$(SWAG) init -g internal/server/server.go

migratestatus:
	go run cmd/main.go migrate status
migrateup: migratestatus
	go run cmd/main.go migrate up
migratedown:
	go run cmd/main.go migrate down

# List of supported platforms (you can add more if needed)
PLATFORMS := linux-amd64 linux-arm64 darwin-amd64 darwin-arm64
PLATFORM_BINARIES := $(addprefix $(BINARY_NAME)-,$(PLATFORMS))

# Default target: build for the current OS and architecture
build: templates
	CGO_ENABLED=0 go build -ldflags="$(build_flags)" -o $(OUTPUT_DIR)/$(BINARY_NAME) ./cmd

# Target to build for all supported platforms
buildall: $(addprefix build-,$(PLATFORMS))

# Individual targets to build for specific platforms
build-%: templates
	CGO_ENABLED=0 GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) go build -ldflags="$(build_flags)" -o $(OUTPUT_DIR)/$(BINARY_NAME)-$(word 1,$(subst -, ,$*))-$(word 2,$(subst -, ,$*))$(if $(findstring windows,$(word 1,$(subst -, ,$*))),.exe) ./cmd

# Target to clean the build directory
cleanbuild:
	rm -rf $(OUTPUT_DIR)

# Target to generate checksums for the release files
buildall-get-checksums: buildall
	(cd $(OUTPUT_DIR) && shasum -a 256 $(PLATFORM_BINARIES) > $(BINARY_NAME)-checksums.sha256)

# Compress already-built binaries matching a glob with UPX.
# Note: macOS (darwin) binaries cannot be compressed with UPX due to code signing.
# Usage: $(call compress_binaries,<glob>,<dir-for-checksums>)
define compress_binaries
	@echo "Compressing binaries with UPX..."
	@if command -v upx >/dev/null 2>&1; then \
		for file in $(1); do \
			if [ -f "$$file" ] && [ "$${file##*.}" != "sha256" ]; then \
				case "$$file/$$(file -b "$$file" 2>/dev/null)" in \
					*darwin*|*Mach-O*) \
						echo "Skipping $$file (macOS binaries cannot be compressed with UPX)"; \
						;; \
					*) \
						echo "Compressing $$file..."; \
						upx --best --lzma "$$file" 2>/dev/null || upx --best "$$file" || exit 1; \
						;; \
				esac; \
			fi \
		done; \
		echo ""; \
		echo "Compression complete. macOS binaries skipped (code signing incompatible with UPX)."; \
	else \
		echo "UPX not found. Install with: brew install upx (macOS) or apt install upx-ucl (Linux)"; \
		exit 1; \
	fi
	@echo "Generating checksums..."
	@(cd $(2) && shasum -a 256 $(PLATFORM_BINARIES) > $(BINARY_NAME)-checksums.sha256)
	@echo "Build complete!"
	@ls -lh $(2)/
endef

# Compressed release builds
buildall-compressed: buildall
	$(call compress_binaries,$(addprefix $(OUTPUT_DIR)/,$(PLATFORM_BINARIES)),$(OUTPUT_DIR))

.PHONY: browser
browser:
	@set -e; base="$$HOME/.config/lili-pinchtab"; bin=pinchtab; \
	if [ -z "$$PINCHTAB_CONFIG" ] && [ -z "$$PINCHTAB_TOKEN" ]; then \
		export PINCHTAB_CONFIG="$$base/config.json"; \
		if [ -r "$$base/token" ]; then PINCHTAB_TOKEN=$$(cat "$$base/token"); export PINCHTAB_TOKEN; fi; \
		if [ -x "$$base/pinchtab" ]; then bin="$$base/pinchtab"; fi; \
		umask 077; mkdir -p "$$base/home"; export HOME="$$base/home" XDG_CONFIG_HOME="$$base/home/.config"; \
	fi; \
	test -n "$$PINCHTAB_TOKEN" && test -f "$$PINCHTAB_CONFIG" || { echo "Configure ~/.config/lili-pinchtab or set PINCHTAB_TOKEN and PINCHTAB_CONFIG (see docs/browser.md)"; exit 1; }; \
	exec "$$bin" server
