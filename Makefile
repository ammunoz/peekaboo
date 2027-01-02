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

.PHONY: build dist addon-archive web test test-go test-godot conformance demo example-sync dev docs-check \
	check verify shellcheck actionlint vuln secrets test-race image-test release-check hooks test-hooks \
	test-update test-update-docker test-backup-hook test-release-gate addon-version-check test-addon-version test-fetch-addon test-install-docker-host example-release example-test test-host-template vm-test

build: web
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION) -X main.commit=$(REVISION)" -o $(BIN)/peekaboo ./cmd/peekaboo
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION) -X main.commit=$(REVISION)" -o $(BIN)/peekaboo-ctl ./cmd/peekaboo-ctl

dist: web
	@set -eu; \
	rm -f dist/SHA256SUMS; \
	for arch in amd64 arm64; do \
		name="peekaboo-$(VERSION)-linux-$$arch"; \
		stage="dist/$$name"; \
		rm -rf "$$stage"; \
		mkdir -p "$$stage/bin"; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION) -X main.commit=$(REVISION)" -o "$$stage/bin/peekaboo" ./cmd/peekaboo; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION) -X main.commit=$(REVISION)" -o "$$stage/bin/peekaboo-ctl" ./cmd/peekaboo-ctl; \
		for bin in "$$stage/bin/peekaboo" "$$stage/bin/peekaboo-ctl"; do \
			if grep -aqF "$(CURDIR)" "$$bin" || grep -aqF "$(HOME)" "$$bin"; then \
				echo "error: $$bin contains a local path" >&2; \
				exit 1; \
			fi; \
		done; \
		(cd "$$stage" && sha256sum bin/peekaboo bin/peekaboo-ctl > bin/SHA256SUMS); \
		cp -R deploy "$$stage/deploy"; \
		cp docker-compose.shared-network.yml "$$stage/docker-compose.shared-network.yml"; \
		cp docker-compose.helper.yml "$$stage/docker-compose.helper.yml"; \
		for f in \
			deploy/docker/peekaboo-update \
			deploy/docker/peekaboo-update.service \
			deploy/docker/peekaboo-update.timer \
			deploy/docker/peekaboo-backup-hook \
			deploy/docker/peekaboo-backup-hook.service \
			deploy/docker/peekaboo-backup-hook.timer \
			deploy/systemd/peekaboo-release@.service \
			deploy/systemd/peekaboo-release-tick@.timer \
			deploy/systemd/peekaboo-release-shutdown@.service \
			deploy/install-docker-host.sh \
			deploy/uninstall-docker-host.sh \
			deploy/update-host-tools.sh \
			deploy/lib/common.sh \
			deploy/tmpfiles/peekaboo-docker-host.conf \
			docker-compose.shared-network.yml \
			docker-compose.helper.yml; do \
			[ -e "$$stage/$$f" ] || { echo "error: $$stage missing $$f" >&2; exit 1; }; \
		done; \
		tar --owner=0 --group=0 --numeric-owner -C dist -czf "dist/$$name.tar.gz" "$$name"; \
		rm -rf "$$stage"; \
	done
	$(MAKE) addon-archive VERSION="$(VERSION)"
	cd dist && sha256sum \
		"peekaboo-$(VERSION)-linux-amd64.tar.gz" \
		"peekaboo-$(VERSION)-linux-arm64.tar.gz" \
		"peekaboo-addon-$(VERSION).zip" > SHA256SUMS

addon-archive:
	$(call require_tools,git python3)
	@set -eu; \
	mkdir -p dist; \
	zip="dist/peekaboo-addon-$(VERSION).zip"; \
	git archive --format=zip -o "$$zip" HEAD addons/peekaboo; \
	python3 -c 'import sys, zipfile; z = zipfile.ZipFile(sys.argv[1]); names = z.namelist(); seen = set(names); need = ["addons/peekaboo/LICENSE", "addons/peekaboo/README.md", "addons/peekaboo/core/build_info.gd"] + [n + ".uid" for n in names if n.startswith("addons/peekaboo/") and n.endswith(".gd")]; missing = [n for n in need if n not in seen]; sys.exit("error: addon archive is missing " + ", ".join(missing)) if missing else None; data = z.read("addons/peekaboo/core/build_info.gd"); sys.exit("error: addon archive still contains $$Format; archive a commit, not a tree") if b"$$Format" in data else None' "$$zip"; \
	(cd dist && sha256sum "peekaboo-addon-$(VERSION).zip" > "peekaboo-addon-$(VERSION).zip.sha256")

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
	$(MAKE) test-update
	$(MAKE) test-backup-hook
	$(MAKE) test-install-docker-host
	$(MAKE) test-host-template
	$(MAKE) test-release-gate
	$(MAKE) addon-version-check
	$(MAKE) test-addon-version
	$(MAKE) test-fetch-addon
	$(GO) test ./...

verify:
	$(MAKE) check
	$(MAKE) test-race
	$(MAKE) test-godot
	$(MAKE) conformance
	$(MAKE) example-test
	$(MAKE) vuln
	$(MAKE) secrets

test-race: web
	$(call require_tools,go gcc)
	CGO_ENABLED=1 $(GO) test -race ./...

# docs-check.sh is Python despite its name, so shellcheck cannot read it.
shellcheck:
	$(call require_tools,shellcheck)
	@v="$$(shellcheck --version | awk '/^version:/ { print $$2 }')"; \
	if [ "$$(printf '%s\n' 0.12.0 "$$v" | sort -V | head -n 1)" != "0.12.0" ]; then \
		echo "error: shellcheck 0.12.0 or newer required (found $$v)" >&2; \
		exit 1; \
	fi
	@files="$$(find scripts deploy examples -type f \( -name '*.sh' -o -name 'peekaboo-update' -o -name 'peekaboo-backup-hook' -o -path 'deploy/host-template/release-gate' \) ! -name 'docs-check.sh' | sort)"; \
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

test-update:
	@bash scripts/test-update.sh

test-backup-hook:
	@bash scripts/test-backup-hook.sh

test-install-docker-host:
	@bash scripts/test-install-docker-host.sh

test-host-template:
	@bash scripts/test-host-template.sh

vm-test:
	@bash scripts/vm/vm-test.sh

example-release:
	@./examples/minimal-game/release.sh

example-test:
	@./examples/minimal-game/tests/server-mode-test.sh
	@./examples/minimal-game/tests/client-test.sh

test-release-gate:
	@bash scripts/test-release-gate.sh

addon-version-check:
	$(call require_tools,git)
	@./scripts/addon-version-check.sh

test-addon-version:
	$(call require_tools,git)
	@bash scripts/test-addon-version.sh

test-fetch-addon:
	$(call require_tools,jq unzip python3)
	@bash scripts/test-fetch-addon.sh

test-update-docker:
	$(call require_tools,$(DOCKER))
	@$(DOCKER) compose version >/dev/null 2>&1 || { echo "error: docker compose not found" >&2; exit 1; }
	DOCKER="$(DOCKER)" ./scripts/test-update-docker.sh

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
	@./scripts/release-check.sh "$$TAG"
