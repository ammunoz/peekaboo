GO ?= $(shell command -v go || echo $(HOME)/.local/go/bin/go)
GODOT ?= godot
BIN := bin
VERSION ?= $(shell git describe --tags --always --dirty | sed 's/^v//')
REVISION ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo dev)
IMAGE ?= peekaboo:test
DOCKER ?= docker
export PATH := $(HOME)/.local/go/bin:$(PATH)
export GODOT

GOVULNCHECK := $(GO) run golang.org/x/vuln/cmd/govulncheck@latest
ACTIONLINT := $(GO) run github.com/rhysd/actionlint/cmd/actionlint@latest
GITLEAKS := $(GO) run github.com/zricethezav/gitleaks/v8@latest

define require_tools
	@for tool in $(1); do \
		command -v "$$tool" >/dev/null 2>&1 || { echo "error: $$tool not found" >&2; exit 1; }; \
	done
endef

.PHONY: build dist web test test-go test-godot conformance demo example-sync dev docs-check \
	check verify shellcheck actionlint vuln secrets test-race image-test release-check hooks test-hooks

build: web
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o $(BIN)/peekaboo ./cmd/peekaboo
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN)/peekaboo-ctl ./cmd/peekaboo-ctl

dist: web
	@set -eu; \
	rm -f dist/SHA256SUMS; \
	for arch in amd64 arm64; do \
		name="peekaboo-$(VERSION)-linux-$$arch"; \
		stage="dist/$$name"; \
		rm -rf "$$stage"; \
		mkdir -p "$$stage/bin"; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o "$$stage/bin/peekaboo" ./cmd/peekaboo; \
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
	git archive --format=zip --prefix=addons/peekaboo/ -o "dist/peekaboo-addon-$(VERSION).zip" HEAD:addons/peekaboo
	cd dist && sha256sum \
		"peekaboo-$(VERSION)-linux-amd64.tar.gz" \
		"peekaboo-$(VERSION)-linux-arm64.tar.gz" \
		"peekaboo-addon-$(VERSION).zip" > SHA256SUMS

web:
	cd web && { [ -d node_modules ] || npm ci --no-audit --no-fund; } && npm run typecheck && npm run build

test: test-go test-godot

test-go: web
	$(GO) test ./...

test-godot:
	$(call require_tools,$(GODOT))
	rm -rf tests/godot/addons/peekaboo
	mkdir -p tests/godot/addons
	cp -r addons/peekaboo tests/godot/addons/peekaboo
	@log="$$(mktemp)"; $(GODOT) --headless --path tests/godot --import >"$$log" 2>&1; rc=$$?; \
	[ $$rc -eq 0 ] || cat "$$log" >&2; rm -f "$$log"; exit $$rc
	$(GODOT) --headless --path tests/godot -s run.gd -- --addon ../../addons/peekaboo

example-sync:
	rm -rf examples/minimal-game/addons/peekaboo
	mkdir -p examples/minimal-game/addons
	cp -r addons/peekaboo examples/minimal-game/addons/peekaboo

conformance: build
	$(call require_tools,$(GODOT))
	./scripts/conformance.sh

demo: build
	./scripts/demo.sh

dev: build
	./bin/peekaboo serve --dev --config scripts/dev.toml

docs-check:
	$(call require_tools,python3)
	./scripts/docs-check.sh

check:
	$(call require_tools,go gofmt node npm shellcheck python3)
	@unformatted="$$(git ls-files -z --cached --others --exclude-standard '*.go' | xargs -0 -r gofmt -l)" || exit 1; \
	if [ -n "$$unformatted" ]; then \
		echo "error: gofmt needed:" >&2; \
		echo "$$unformatted" >&2; \
		exit 1; \
	fi
	$(MAKE) web
	$(GO) vet ./...
	$(MAKE) shellcheck
	$(MAKE) actionlint
	$(MAKE) docs-check
	$(MAKE) test-hooks
	$(GO) test ./...

verify:
	$(MAKE) check
	$(MAKE) test-race
	$(MAKE) test-godot
	$(MAKE) conformance
	$(MAKE) vuln
	$(MAKE) secrets

test-race: web
	$(call require_tools,go gcc)
	CGO_ENABLED=1 $(GO) test -race ./...

# docs-check.sh is Python despite its name, so shellcheck cannot read it.
shellcheck:
	$(call require_tools,shellcheck)
	@files="$$(find scripts deploy -type f -name '*.sh' ! -name 'docs-check.sh' | sort)"; \
	if [ -d .githooks ]; then files="$$files $$(find .githooks -type f | sort)"; fi; \
	shellcheck $$files

actionlint:
	$(call require_tools,go)
	$(ACTIONLINT)

hooks:
	$(call require_tools,git)
	git config core.hooksPath .githooks

test-hooks:
	$(call require_tools,git)
	./scripts/test-hooks.sh

vuln:
	$(call require_tools,go)
	$(GOVULNCHECK) ./...

secrets:
	$(call require_tools,go git)
	$(GITLEAKS) git --config .gitleaks.toml --redact --log-opts=--all .
	$(GITLEAKS) git --config .gitleaks.toml --redact --pre-commit .
	$(GITLEAKS) git --config .gitleaks.toml --redact --staged .

image-test:
	$(call require_tools,$(DOCKER))
	@$(DOCKER) compose version >/dev/null 2>&1 || { echo "error: docker compose not found" >&2; exit 1; }
	IMAGE="$(IMAGE)" VERSION="$(VERSION)" REVISION="$(REVISION)" DOCKER="$(DOCKER)" ./scripts/image-test.sh

release-check: export TAG := $(value TAG)
release-check:
	@if [ -z "$$TAG" ]; then \
		echo "error: TAG is required (for example TAG=v0.1.0)" >&2; \
		exit 1; \
	fi
	@version="$$(sed -n 's/^version="\(.*\)"$$/\1/p' addons/peekaboo/plugin.cfg)"; \
	if [ -z "$$version" ]; then \
		echo "error: could not read version from addons/peekaboo/plugin.cfg" >&2; \
		exit 1; \
	fi; \
	if [ "$$TAG" != "v$$version" ]; then \
		echo "error: TAG $$TAG does not match addon version v$$version" >&2; \
		exit 1; \
	fi
