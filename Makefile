.PHONY: help dev dev-api dev-web web build test precheck hooks fmt tidy docker clean demo-video-lint demo-videos

BINARY ?= rivolt
PKG := ./...
# VERSION stamps the compiled binary. Defaults to `git describe` when
# available (e.g. v0.1.0, v0.1.0-3-gabcdef1), falling back to "dev".
VERSION ?= $(shell git describe --tags --dirty --always 2>/dev/null || echo dev)

help:
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*##/ {printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

dev-api: ## Run the Go server locally (requires DATABASE_URL → a running Postgres)
	go run ./cmd/rivolt

dev-web: ## Run the Vite dev server locally; proxies /api → :8080
	cd web && npm install && npm run dev

web: ## Build the web bundle into internal/web/dist
	cd web && npm install && npm run build

build: web ## Build the Go binary with embedded web assets
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/$(BINARY) ./cmd/rivolt

test: ## Run Go tests
	go test $(PKG)

# The source-only policy tests that most often turn a first PR run red (Nov 28 to Dec 10: the owner-write fence 10 times,
# module boundaries 5, the starter lint 4), plus go vet. They read the tree and need no database, so they take seconds
# once the build cache is warm instead of a CI round trip. The pre-push hook (make hooks) runs this.
PRECHECK_RUN := TestStarterLint|TestRoutesPerRole|TestNoRealVehicleIDsInTheTree|TestTripFixturesAreTheServersOwnAnswers
precheck: ## Fast pre-push checks: go vet and the source policy tests CI fails on most
	@test -f internal/web/dist/index.html || { mkdir -p internal/web/dist && echo '<!-- placeholder --><p>build with make web</p>' > internal/web/dist/index.html; }
	go vet $(PKG)
	go test -count=1 ./internal/fence ./internal/arch
	go test -count=1 -run '$(PRECHECK_RUN)' ./cmd/rivolt ./internal/privacy ./internal/api

hooks: ## Use the repo's git hooks (.githooks/pre-push runs make precheck when the push changes Go code)
	git config core.hooksPath .githooks

demo-video-lint: ## Lint the demo-video clip scripts, captions and manifest (tools/demo-video)
	node --test tools/demo-video/lint.test.cjs
	node tools/demo-video/lint.cjs

demo-videos: ## Re-record the demo videos from demo.rivolt.dev into tools/demo-video/out (CLIP=name for one clip)
	tools/demo-video/make-demo-videos $(or $(CLIP),all)

fmt: ## Format Go code
	go fmt $(PKG)

tidy: ## Tidy go.mod
	go mod tidy

docker: ## Build production docker image
	docker compose build

docker-up: ## Run production image via docker compose
	docker compose up -d

clean:
	rm -rf bin dist web/dist internal/web/dist
	mkdir -p internal/web/dist
	@echo '<!-- placeholder --><p>build with make web</p>' > internal/web/dist/index.html
