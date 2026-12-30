GO ?= $(shell command -v go || echo $(HOME)/.local/go/bin/go)
GODOT ?= godot
BIN := bin
VERSION ?= $(shell git describe --tags --always --dirty)
export PATH := $(HOME)/.local/go/bin:$(PATH)

.PHONY: build dist web test test-go test-godot conformance demo example-sync dev docs-check

build: web
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN)/peekaboo ./cmd/peekaboo
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN)/peekaboo-ctl ./cmd/peekaboo-ctl

dist: web
	@set -eu; \
	for arch in amd64 arm64; do \
		name="peekaboo-$(VERSION)-linux-$$arch"; \
		stage="dist/$$name"; \
		rm -rf "$$stage"; \
		mkdir -p "$$stage/bin"; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath -ldflags="-s -w" -o "$$stage/bin/peekaboo" ./cmd/peekaboo; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath -ldflags="-s -w" -o "$$stage/bin/peekaboo-ctl" ./cmd/peekaboo-ctl; \
		for bin in "$$stage/bin/peekaboo" "$$stage/bin/peekaboo-ctl"; do \
			if grep -aqF "$(CURDIR)" "$$bin" || grep -aqF "$(HOME)" "$$bin"; then \
				echo "error: $$bin contains a local path" >&2; \
				exit 1; \
			fi; \
		done; \
		(cd "$$stage" && sha256sum bin/peekaboo bin/peekaboo-ctl > bin/SHA256SUMS); \
		cp -R deploy "$$stage/deploy"; \
		tar --owner=0 --group=0 --numeric-owner -C dist -czf "dist/$$name.tar.gz" "$$name"; \
		rm -rf "$$stage"; \
	done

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

demo: build
	./scripts/demo.sh

dev: build
	./bin/peekaboo serve --dev --config scripts/dev.toml

docs-check:
	./scripts/docs-check.sh
