.PHONY: fmt check pre-commit install-hooks nl-test nl-test-ci smoke-subagents smoke-subagents-live build install check-main-branch smoke smoke-live smoke-clean smoke-hooks-live smoke-skills-clean smoke-skills-live verify clean
.PHONY: smoke-mcp-management smoke-mcp-live smoke-mcp-duplex test-mcp-syntax
.PHONY: smoke-mcp-contract smoke-transcript-fidelity smoke-transcript-cross smoke-continue-live
.PHONY: smoke-mcp-presets smoke-presets smoke-mcp-effort-live smoke-mcp-isolation-live
.PHONY: check-update-platforms e2e

# Schema validation reuses the protocol module's ajv; empty when the module dir is unresolvable, and the smoke reports it skipped.
SESSIONMAN_PROTOCOL_DIR ?= $(shell go list -m -f '{{.Dir}}' github.com/xhcz/sessionman/protocol/transcript 2>/dev/null)

fmt:
	gofmt -w cmd internal

check:
	./.githooks/pre-commit

pre-commit: check

install-hooks:
	git config core.hooksPath .githooks

NLTEST ?= $(shell if command -v nl-test >/dev/null 2>&1; then echo nl-test; elif [ -d ../nl-test ]; then echo "go -C ../nl-test run ./cmd/nl-test"; fi)

nl-test:
	@if [ -z "$(NLTEST)" ]; then echo "nl-test not installed; skipping" >&2; exit 0; fi
	$(NLTEST) run --dir nl-tests

nl-test-ci:
	@if [ -z "$(NLTEST)" ]; then echo "nl-test not installed; skipping" >&2; exit 0; fi
	$(NLTEST) run --dir nl-tests --format github --diff-base origin/main

check-update-platforms:
	@task_dir=$$(mktemp -d); trap 'rm -rf "$$task_dir"' EXIT; \
	for task_os in darwin linux windows; do \
	  for task_arch in amd64 arm64; do \
	    GOOS=$$task_os GOARCH=$$task_arch go build -trimpath -o "$$task_dir/sm-$$task_os-$$task_arch" ./cmd/sm || exit 1; \
	  done; \
	done

smoke-subagents: smoke-mcp-duplex

smoke-subagents-live: smoke-mcp-live smoke-mcp-duplex

build:
	mkdir -p bin
	go build -trimpath -o bin/sm ./cmd/sm

check-main-branch:
	@branch="$$(git rev-parse --abbrev-ref HEAD 2>/dev/null || true)"; \
	if [ "$$branch" != "main" ]; then \
		echo "Error: make install must be run from the main branch (current: $${branch:-unknown}). Please merge your changes into main before installing to prevent divergence." >&2; \
		exit 1; \
	fi

install: check-main-branch build
	install -m 0755 bin/sm "$${SM_INSTALL_DIR:-$$HOME/.local/bin}/sm"

e2e: build
	node test/e2e/isolation-matrix.mjs "$(CURDIR)/bin/sm"

smoke-mcp-duplex: build
	node test/smoke/mcp-duplex.mjs "$(CURDIR)/bin/sm"

smoke-mcp-live: build
	node test/smoke/mcp-live.mjs "$(CURDIR)/bin/sm"

smoke-mcp-management: build
	node test/smoke/mcp-management.mjs "$(CURDIR)/bin/sm"

smoke-mcp-contract: build
	node test/smoke/mcp-contract.mjs "$(CURDIR)/bin/sm"

smoke-mcp-presets: build
	node test/smoke/mcp-presets.mjs "$(CURDIR)/bin/sm"

smoke-presets: build
	node test/smoke/presets.mjs "$(CURDIR)/bin/sm"

smoke-transcript-fidelity: build
	node test/smoke/transcript-fidelity.mjs "$(CURDIR)/bin/sm" "$(SESSIONMAN_PROTOCOL_DIR)"

smoke-transcript-cross: build
	node test/smoke/transcript-cross.mjs "$(CURDIR)/bin/sm"

.PHONY: smoke-transcript-cross-live
smoke-transcript-cross-live: build
	node test/smoke/transcript-cross.mjs "$(CURDIR)/bin/sm" --live

smoke-continue-live: build
	node test/smoke/continue-roundtrip-live.mjs "$(CURDIR)/bin/sm"

smoke-mcp-effort-live: build
	node test/smoke/mcp-roles-effort-live.mjs "$(CURDIR)/bin/sm"

smoke-mcp-isolation-live: build
	node test/smoke/mcp-isolation-live.mjs "$(CURDIR)/bin/sm"

test-mcp-syntax:
	for file in test/smoke/mcp-*.mjs test/smoke/agy-*.mjs test/smoke/presets.mjs; do node --check "$$file" || exit 1; done
	python3 -c 'import ast; from pathlib import Path; ast.parse(Path("test/smoke/pty-host.py").read_text())'

smoke: build
	./bin/sm version
	./bin/sm --yaml status >/dev/null
	./bin/sm --json agent list >/dev/null
	./bin/sm --yaml agent list >/dev/null
	./bin/sm --json skill list >/dev/null
	./bin/sm --json hook list >/dev/null
	./bin/sm agent install codex --dry-run >/dev/null
	./bin/sm --yaml auth login codex --dry-run >/dev/null
	./bin/sm agent run codex --model smoke-test --dry-run >/dev/null
	echo '{"summary":{"id":"test","provider":"claude","message_count":0},"messages":[]}' | ./bin/sm convert to claude >/dev/null
	node test/smoke/transcript-fidelity.mjs "$(CURDIR)/bin/sm" "$(SESSIONMAN_PROTOCOL_DIR)" >/dev/null
	node test/smoke/transcript-cross.mjs "$(CURDIR)/bin/sm" >/dev/null

smoke-live: build
	./bin/sm --json agent models codex >/dev/null
	./bin/sm --json agent models pi >/dev/null
	SM_LOG=debug ./bin/sm --json agent list >/dev/null 2>&1
	node test/smoke/transcript-cross.mjs "$(CURDIR)/bin/sm" --live

smoke-clean:
	docker build --no-cache --target agents-clean -f test/smoke/Dockerfile -t sessionman-smoke-clean .

smoke-hooks-live: build
	sh test/smoke/hooks-live.sh "$(CURDIR)/bin/sm"

smoke-skills-clean:
	docker build --no-cache --target skills-clean -f test/smoke/Dockerfile -t sessionman-smoke-skills-clean .

smoke-skills-live: build
	sh test/smoke/skills-live.sh "$(CURDIR)/bin/sm"

verify: build smoke test-pi-bridge

clean:
	rm -f bin/sm

.PHONY: smoke-claude-models
smoke-claude-models: build
	./bin/sm --json agent models claude
	./bin/sm status

.PHONY: test-pi-bridge
test-pi-bridge:
	node test/bridge/pi-delegation.mjs

.PHONY: smoke-mcp-duplex-live
smoke-mcp-duplex-live: build
	node test/smoke/mcp-duplex-live.mjs "$(CURDIR)/bin/sm"

.PHONY: smoke-agy-native-live smoke-agy-duplex-live smoke-agy-extensions-live
smoke-agy-native-live: build
	node test/smoke/agy-native-live.mjs "$(CURDIR)/bin/sm"

smoke-agy-duplex-live: build
	node test/smoke/agy-duplex-live.mjs "$(CURDIR)/bin/sm"

smoke-agy-extensions-live: build
	node test/smoke/agy-extensions-live.mjs "$(CURDIR)/bin/sm"

.PHONY: demo demo-build
demo-build:
	go build -o /tmp/sm-vhs-demo ./docs/demo

demo:
	vhs docs/demo.tape
