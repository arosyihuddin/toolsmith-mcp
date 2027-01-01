GO ?= go
BUN ?= bun
CLI := ./dist/toolsmith-go

.PHONY: help cli install update start stop restart status logs uninstall purge test build build-ui build-go build-migration dev-go package-go-release

help:
	@echo "Toolsmith (Go backend)"
	@echo ""
	@echo "  make install       Build and install per-user under ~/.toolsmith"
	@echo "  make update        Update the per-user installation"
	@echo "  make start         Start the systemd user service"
	@echo "  make stop          Stop the systemd user service"
	@echo "  make restart       Restart the systemd user service"
	@echo "  make status        Show service status"
	@echo "  make logs          Follow service logs"
	@echo "  make uninstall     Remove app, preserve user data"
	@echo "  make purge         Remove app and all ~/.toolsmith data"
	@echo ""
	@echo "  make test          Run Go tests"
	@echo "  make build         Build the Go backend"
	@echo "  make build-ui      Build the internal SvelteKit SPA (Bun is bundled for eval in releases)"
	@echo "  make build-go      Build the Go backend to dist/toolsmith-go"
	@echo "  make dev-go        Run the Dev server (port 48766) with auto reload"
	@echo "  make build-migration Build UI and Go backend"
	@echo "  make package-go-release VERSION=x.y.z COMMIT=<sha> Build local Go release archives (no publish)"

cli: build-go
	$(CLI)

install: build-go
	$(CLI) install

update: build-go
	$(CLI) update

start: build-go
	$(CLI) start

stop: build-go
	$(CLI) stop

restart: build-go
	$(CLI) restart

status: build-go
	$(CLI) status

logs: build-go
	$(CLI) logs

uninstall: build-go
	$(CLI) uninstall

purge: build-go
	$(CLI) uninstall --purge

test:
	cd backend-go && $(GO) test ./...

build: build-go

build-ui:
	$(BUN) run build:ui

build-go:
	GO="$(GO)" ./scripts/build-go.sh

build-migration: build-ui build-go

# Restarts the Dev server whenever backend-go changes; Ctrl+C stops both.
dev-go: build-go
	cd backend-go && $(GO) build -o ../dist/toolsmith-devwatch ./cmd/devwatch
	GO="$(GO)" MCP_HTTP_PORT=48766 TOOLSMITH_CONFIG=$(CURDIR)/config.yml TOOLSMITH_DATA_DIR=$(CURDIR)/data TOOLSMITH_UI_DIR=$(CURDIR)/dist/ui ./dist/toolsmith-devwatch -dir backend-go -bin ./dist/toolsmith-go -- ./scripts/build-go.sh

package-go-release: build-ui
	@test -n "$(VERSION)" || (echo "Set VERSION=x.y.z" >&2; exit 2)
	@test -n "$(COMMIT)" || (echo "Set COMMIT=<sha>" >&2; exit 2)
	./scripts/package-go-release.sh "$(VERSION)" "$(COMMIT)"
