.PHONY: ha-app help build build-frontend build-all build-headless build-headless-all test clean run lint coverage bench bench-ci openapi openapi-check fmt vet deps update-deps install dev

BINARY_NAME=modbridge
VERSION?=$(shell cat version.txt 2>/dev/null || echo "dev")
BUILD_TIME?=$(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS=-ldflags "-s -w -X main.Version=$(VERSION) -X main.BuildTime=$(BUILD_TIME)"

help: ## Show this help message
	@echo 'Usage: make [target]'
	@echo ''
	@echo 'Available targets:'
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  %-15s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: build-frontend ## Build the application
	@echo "Building $(BINARY_NAME)..."
	go build $(LDFLAGS) -o $(BINARY_NAME) .

build-frontend: ## Build the frontend
	@echo "Building frontend..."
	cd frontend && npm ci
	cd frontend && npm run build
	rm -rf pkg/web/dist
	cp -r frontend/dist pkg/web/dist
	@echo "Frontend built and copied to pkg/web/dist"

ha-app: ## Package the local Home Assistant OS app
	python scripts/package_ha_app.py

# Cross-compiling needs CGO because of go-sqlite3, so each target needs its
# own C compiler. These are the targets CI actually releases; other platforms
# would need a matching cross-toolchain installed.
#   linux/arm64 -> gcc-aarch64-linux-gnu
#   linux/arm   -> gcc-arm-linux-gnueabihf
build-all: ## Build for the released platforms (needs cross-compilers, see comment)
	@echo "Building for all platforms..."
	CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
		go build $(LDFLAGS) -trimpath -o bin/$(BINARY_NAME)-linux-amd64 .
	CGO_ENABLED=1 GOOS=linux GOARCH=arm64 CC=aarch64-linux-gnu-gcc \
		go build $(LDFLAGS) -trimpath -o bin/$(BINARY_NAME)-linux-arm64 .
	CGO_ENABLED=1 GOOS=linux GOARCH=arm GOARM=7 CC=arm-linux-gnueabihf-gcc \
		go build $(LDFLAGS) -trimpath -o bin/$(BINARY_NAME)-linux-arm .

test: ## Run tests
	@echo "Running tests..."
	go list -f '{{if or (len .TestGoFiles) (len .XTestGoFiles)}}{{.ImportPath}}{{end}}' ./... | xargs go test -v -race -coverprofile=coverage.txt -covermode=atomic

bench: ## Run performance benchmarks
	@echo "Running benchmarks..."
	go test -run '^$$' -bench 'BenchmarkProxy(Connection|Request|Concurrent)$$' -benchmem ./pkg/testing/performance

bench-ci: ## Run benchmark regression guardrails for CI
	@echo "Running benchmark guardrails..."
	./scripts/ci/check_bench.sh

openapi: ## Generate OpenAPI spec file
	@echo "Generating docs/openapi.json..."
	go run ./cmd/openapi > docs/openapi.json

openapi-check: ## Verify generated OpenAPI spec matches committed file
	@echo "Checking OpenAPI spec consistency..."
	go run ./cmd/openapi > docs/openapi.generated.json
	python -m json.tool docs/openapi.generated.json > /dev/null
	diff -u docs/openapi.json docs/openapi.generated.json
	rm -f docs/openapi.generated.json

coverage: test ## Generate coverage report
	@echo "Generating coverage report..."
	go tool cover -html=coverage.txt -o coverage.html
	@echo "Coverage report generated: coverage.html"

lint: ## Run linter
	@echo "Running linter..."
	@which golangci-lint > /dev/null || (echo "golangci-lint not installed. Install from https://golangci-lint.run/usage/install/" && exit 1)
	golangci-lint run --timeout=5m

fmt: ## Format code
	@echo "Formatting code..."
	go fmt ./...
	gofmt -s -w .

vet: ## Run go vet
	@echo "Running go vet..."
	go vet ./...

clean: ## Clean build artifacts
	@echo "Cleaning..."
	rm -f $(BINARY_NAME)
	rm -f coverage.txt coverage.html
	rm -rf bin/
	rm -rf frontend/dist
	rm -rf pkg/web/dist
	rm -f *.log

run: build ## Build and run the application
	@echo "Running $(BINARY_NAME)..."
	./$(BINARY_NAME)

deps: ## Download dependencies
	@echo "Downloading dependencies..."
	go mod download
	go mod tidy

update-deps: ## Update dependencies
	@echo "Updating dependencies..."
	go get -u ./...
	go mod tidy

install: build ## Install the binary
	@echo "Installing $(BINARY_NAME)..."
	go install $(LDFLAGS) ./main.go

dev: ## Run in development mode with live reload (requires air)
	@which air > /dev/null || (echo "air not installed. Install with: go install github.com/cosmtrek/air@latest" && exit 1)
	air

build-headless: ## Build headless variant (full feature set, no embedded web UI)
	@echo "Building headless variant..."
	go build -tags headless -ldflags="-s -w -X main.Version=$(VERSION)-headless" -trimpath -o modbridge-headless .

# Cross targets need CGO plus a matching cross-compiler (go-sqlite3):
#   CC_ARM64=aarch64-linux-gnu-gcc make build-headless-all
# CI installs the cross-toolchains; locally build the native target only.
build-headless-all: ## Build headless for linux platforms (CC_ARM64/CC_ARM for cross)
	@echo "Building headless for linux platforms..."
	GOOS=linux GOARCH=amd64 go build -tags headless -ldflags="-s -w -X main.Version=$(VERSION)-headless" -trimpath -o bin/modbridge-headless-linux-amd64 .
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) go build -tags headless -ldflags="-s -w -X main.Version=$(VERSION)-headless" -trimpath -o bin/modbridge-headless-linux-arm64 .
	GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=1 CC=$(CC_ARM) go build -tags headless -ldflags="-s -w -X main.Version=$(VERSION)-headless" -trimpath -o bin/modbridge-headless-linux-arm .

.DEFAULT_GOAL := help
