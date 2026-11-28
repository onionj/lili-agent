OUTPUT_DIR := ./dist
version := 0.1.0
BINARY_NAME := lili-agent

run: templates
	go run cmd/main.go serve

runtest: templates
	go test ./... -v

.PHONY: templates
templates:
	templ generate

# Compile-checks the debug-tagged operator tooling, which the untagged build ignores.
vet-debug:
	go vet -tags $(DEBUG_TAGS) ./...
	go build -tags $(DEBUG_TAGS) ./...

testcover: templates
	go test ./... -coverprofile=coverage.out -coverpkg=./internal/...,./pkg/...,./cmd/...
	go tool cover -html=coverage.out
	@echo ""
	@echo "Coverage Summary:"
	@go tool cover -func=coverage.out | grep total:

cleantest:
	go clean -testcache 

swag-gen:
	~/go/bin/swag init -g internal/server/server.go

migratestatus:
	go run cmd/main.go migrate status
migrateup: migratestatus
	go run cmd/main.go migrate up
migratedown:
	go run cmd/main.go migrate down

# List of supported platforms (you can add more if needed)
PLATFORMS := linux-amd64 linux-arm64 darwin-amd64 darwin-arm64

# Debug builds add the "debug" tag, which enables operator-only tooling (the user soft-delete
# commands). Production builds must never carry it.
DEBUG_TAGS := debug
DEBUG_DIR := $(OUTPUT_DIR)/debug

# Default target: build for the current OS and architecture
build: templates
	CGO_ENABLED=0 go build -ldflags="-s -w -X main.version=$(version)" -o $(OUTPUT_DIR)/$(BINARY_NAME) ./cmd

# Debug build for the current OS and architecture
build-debug: templates
	@mkdir -p $(DEBUG_DIR)
	CGO_ENABLED=0 go build -tags $(DEBUG_TAGS) -ldflags="-s -w -X main.version=$(version)-debug" -o $(DEBUG_DIR)/$(BINARY_NAME) ./cmd

# Target to build for all supported platforms
buildall: $(addprefix build-,$(PLATFORMS))

# Debug variants for all supported platforms
buildall-debug: $(addprefix debug-,$(PLATFORMS))

# Individual targets to build for specific platforms
build-%: templates
	CGO_ENABLED=0 GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) go build -ldflags="-s -w -X main.version=$(version)" -o $(OUTPUT_DIR)/$(BINARY_NAME)-$(word 1,$(subst -, ,$*))-$(word 2,$(subst -, ,$*))$(if $(findstring windows,$(word 1,$(subst -, ,$*))),.exe) ./cmd

# Individual debug targets to build for specific platforms.
# Named "debug-<os>-<arch>" so it cannot collide with the "build-%" pattern above.
debug-%: templates
	@mkdir -p $(DEBUG_DIR)
	CGO_ENABLED=0 GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) go build -tags $(DEBUG_TAGS) -ldflags="-s -w -X main.version=$(version)-debug" -o $(DEBUG_DIR)/$(BINARY_NAME)-$(word 1,$(subst -, ,$*))-$(word 2,$(subst -, ,$*))$(if $(findstring windows,$(word 1,$(subst -, ,$*))),.exe) ./cmd

# Target to clean the build directory
cleanbuild:
	rm -rf $(OUTPUT_DIR)

# Target to generate checksums for the release files
buildall-get-checksums: buildall
	(cd $(OUTPUT_DIR) && shasum -a 256 * > $(BINARY_NAME)-checksums.sha256)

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
						upx --best --lzma "$$file" 2>/dev/null || upx --best "$$file" || echo "Failed to compress $$file"; \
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
	@(cd $(2) && shasum -a 256 $(BINARY_NAME)* > $(BINARY_NAME)-checksums.sha256)
	@echo "Build complete!"
	@ls -lh $(2)/
endef

# Compressed release builds
buildall-compressed: buildall
	$(call compress_binaries,$(OUTPUT_DIR)/$(BINARY_NAME)-*,$(OUTPUT_DIR))

# Compressed debug builds (current platform and all platforms)
build-debug-compressed: build-debug
	$(call compress_binaries,$(DEBUG_DIR)/$(BINARY_NAME),$(DEBUG_DIR))

buildall-debug-compressed: buildall-debug
	$(call compress_binaries,$(DEBUG_DIR)/$(BINARY_NAME)-*,$(DEBUG_DIR))
