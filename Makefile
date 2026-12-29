GO ?= $(shell command -v go || echo $(HOME)/.local/go/bin/go)
GODOT ?= godot
BIN := bin
export PATH := $(HOME)/.local/go/bin:$(PATH)

.PHONY: build web test test-go test-godot conformance example-sync dev docs-check

build: web
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN)/peekaboo ./cmd/peekaboo
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN)/peekaboo-ctl ./cmd/peekaboo-ctl

web:
	cd web && { [ -d node_modules ] || npm ci --no-audit --no-fund; } && npm run typecheck && npm run build

test: test-go test-godot

test-go: web
	$(GO) test ./...

test-godot:
	rm -rf tests/godot/addons/peekaboo
	mkdir -p tests/godot/addons
	cp -r addons/peekaboo tests/godot/addons/peekaboo
	$(GODOT) --headless --path tests/godot --import >/dev/null 2>&1 || echo 'godot import returned non-zero (ignored)'
	$(GODOT) --headless --path tests/godot -s run.gd -- --addon ../../addons/peekaboo

example-sync:
	rm -rf examples/minimal-game/addons/peekaboo
	mkdir -p examples/minimal-game/addons
	cp -r addons/peekaboo examples/minimal-game/addons/peekaboo

conformance: build
	./scripts/conformance.sh

dev: build
	./bin/peekaboo serve --dev --config scripts/dev.toml

docs-check:
	./scripts/docs-check.sh
