# Tonnen-Ticker: shortcuts for everyday tasks.
# Go is not installed on this machine, so every Go command runs inside the
# official golang Docker image (same version as the production build).
# If "go" is ever found on the PATH, it is used directly instead.

GO_IMAGE   ?= golang:1.27-alpine
CACHE_DIR  ?= $(HOME)/.cache/muellbot-go
WEB_PORT   ?= 8095
IMAGE      ?= muellbot:dev
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

# Run as the current user so files created by Go are not owned by root.
DOCKER_GO = docker run --rm -u $(shell id -u):$(shell id -g) \
	-v $(CURDIR):/src -v $(CACHE_DIR):/cache -w /src \
	-e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -e HOME=/tmp \
	-e CGO_ENABLED=0 $(GO_IMAGE)

HAVE_GO := $(shell command -v go 2>/dev/null)
ifdef HAVE_GO
GO    = go
GOFMT = gofmt
else
GO    = $(DOCKER_GO) go
GOFMT = $(DOCKER_GO) gofmt
endif

.PHONY: help test vet fmt lint build run docker tidy golden coverage-data fixtures

help: ## Show this list
	@grep -E '^[a-z]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  make %-8s %s\n", $$1, $$2}'

$(CACHE_DIR):
	mkdir -p $(CACHE_DIR)

test: | $(CACHE_DIR) ## Run all tests
	$(GO) test $(TESTFLAGS) ./...

vet: | $(CACHE_DIR) ## Run go vet
	$(GO) vet ./...

fmt: | $(CACHE_DIR) ## Format all Go files
	$(GOFMT) -w .

lint: | $(CACHE_DIR) ## Check formatting and run go vet (fails if a file needs formatting)
	@out="$$($(GOFMT) -l .)"; if [ -n "$$out" ]; then echo "Needs formatting (run make fmt):"; echo "$$out"; exit 1; fi
	$(GO) vet ./...

build: | $(CACHE_DIR) ## Build the binary into ./bin/muellbot
	$(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/muellbot ./cmd/muellbot

# Starts the bot in Docker with the settings from .env and the database in ./data.
# The status page is then at http://localhost:$(WEB_PORT)
run: | $(CACHE_DIR) ## Run the bot locally (needs a .env file, see .env.example)
	@test -f .env || { echo "No .env file. Copy .env.example to .env and fill in your TEST bot token."; exit 1; }
	@mkdir -p data
	@# The program is built first and then started with "exec", so it becomes the container's
	@# main process and receives Ctrl+C directly (with "go run" it would not).
	@# The fixed name stops you from accidentally running two copies on the same test bot.
	docker run --rm -i $$([ -t 0 ] && echo -t) --name muellbot-dev -u $(shell id -u):$(shell id -g) \
		-v $(CURDIR):/src -v $(CACHE_DIR):/cache -w /src \
		-e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -e HOME=/tmp -e CGO_ENABLED=0 \
		--env-file .env -e DB_PATH=/src/data/muellbot.db -e WEB_ADDR=:8080 \
		-p $(WEB_PORT):8080 $(GO_IMAGE) \
		sh -c 'go build -ldflags "-X main.version=$(VERSION)" -o /tmp/muellbot ./cmd/muellbot && exec /tmp/muellbot'

docker: ## Build the production image locally
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .
	@docker image ls $(IMAGE) --format 'Image size: {{.Size}}'

tidy: | $(CACHE_DIR) ## Tidy go.mod / go.sum
	$(GO) mod tidy

golden: | $(CACHE_DIR) ## Rewrite the golden files of the bot screens after an intended change
	$(GO) test ./internal/bot/screens -update

# Rebuilds the street index and the postal-code lists from the public OpenPLZ data
# (needs internet on the first run; the 55 MB download is cached in ./.cache).
# Review the git diff afterwards and commit it. Add -refresh via ARGS="-refresh" to download again.
coverage-data: | $(CACHE_DIR) ## Rebuild street index + postal codes from OpenPLZ (see PLAN.md 3.9)
	$(GO) run ./cmd/coverage-data $(ARGS)

# Re-records the aha test fixtures from the live website (about 10 requests, one per
# second). Only needed when aha changes its page; review the git diff afterwards.
fixtures: | $(CACHE_DIR) ## Re-record the aha test fixtures from the live website
	$(GO) run ./cmd/aha-fixtures
