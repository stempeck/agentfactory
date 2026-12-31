.PHONY: build build-webui install clean clean-venv test test-web conformance generate test-integration lock check-formulas sync-formulas install-hooks check-skills sync-skills check-formula-skills check-regen verify-teardown

BINARY := af
BUILD_DIR := .

# Python toolchain for integration tests. The Python MCP server
# (py/issuestore/server.py) requires Python 3.12.x exactly — install.go's
# checkPython312 enforces this at runtime. The venv pins aiohttp/sqlalchemy
# from py/requirements.txt; no separate lockfile is needed because the
# requirements file itself uses == pins.
PYTHON ?= python3.12
VENV := .venv
VENV_MARKER := $(VENV)/.installed
PY_REQS := py/requirements.txt
LOCK_VENV ?= $(HOME)/.cache/af-lock-venv
LOCK_CACHE ?= $(HOME)/.cache/af-lock-cache

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TIME := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

LDFLAGS := -X github.com/stempeck/agentfactory/internal/cmd.Version=$(VERSION) \
           -X github.com/stempeck/agentfactory/internal/cmd.Commit=$(COMMIT) \
           -X github.com/stempeck/agentfactory/internal/cmd.BuildTime=$(BUILD_TIME) \
           -X main.sourceRoot=$(CURDIR)

generate:
	@true

build: check-formulas check-skills check-formula-skills
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) ./cmd/af

# Phase 5: build the optional web console from its OWN module (web/go.mod). The source package is
# web/cmd/afweb (package main); the output/installed/launched binary is named `webui` — the
# container entrypoint guard and the Phase-5 ACs all key on that name. af-core never references
# this target or its output (cross-review H-3). Built standalone, NOT part of `build`, so af-core
# build/test stay independent of the web module.
build-webui:
	cd web && CGO_ENABLED=0 go build -o ../webui ./cmd/afweb

# Both binaries go in by rename: Linux refuses to write over a running executable (ETXTBSY), and a
# rename leaves a running af or console on its old file. An installed console is rebuilt so it never
# lags af; a console that does not build must never fail the af install, so it is left as it was.
# webui-relaunch.sh then has each running console replaced by the new build.
install: build install-hooks
	mkdir -p ~/.local/bin
	@console=; if [ -x "$$HOME/.local/bin/webui" ]; then console=installed; fi; \
	install -m 0755 $(BUILD_DIR)/$(BINARY) "$$HOME/.local/bin/.$(BINARY).new.$$$$" && mv -f "$$HOME/.local/bin/.$(BINARY).new.$$$$" "$$HOME/.local/bin/$(BINARY)" || exit 1; \
	if [ -n "$$console" ] && ! $(MAKE) --no-print-directory build-webui; then \
		echo "make install: warning: the installed web console could not be rebuilt; ~/.local/bin/webui is unchanged" >&2; \
	elif [ -f webui ]; then \
		install -m 0755 webui "$$HOME/.local/bin/.webui.new.$$$$" && mv -f "$$HOME/.local/bin/.webui.new.$$$$" "$$HOME/.local/bin/webui" || exit 1; \
	fi; \
	sh ./webui-relaunch.sh

install-hooks:
	cp hooks/protect-agent-scaffold.sh .git/hooks/pre-commit

clean: clean-venv
	rm -f $(BUILD_DIR)/$(BINARY)

clean-venv:
	rm -rf $(VENV)

AF_TEST_TMPDIR := $(HOME)/.cache/af-test

test:
	@mkdir -p $(AF_TEST_TMPDIR)
	TMPDIR=$(AF_TEST_TMPDIR) GOTMPDIR=$(AF_TEST_TMPDIR) CGO_ENABLED=0 go test ./...

# Issue #620 Gap 7: the web console is a SEPARATE Go module (web/go.mod), invisible to the root
# `go test ./...` above — so `make test` alone proves NOTHING about a web change, and CI has no
# path filters, which makes a red PR the first signal. This is the EXACT command the CI web-unit
# lane runs (.github/workflows/test.yml:86), so local dev mirrors that lane.
# Deliberately sets no TMPDIR/GOTMPDIR/CGO_ENABLED, unlike `test` above and the web half of
# `test-integration` below: the web module's one exec-sensitive test finds an exec-capable temp
# dir itself (web/internal/entrypoint/guard_test.go execCapableTempDir), and any env this target
# adds beyond the lane's would make the local run more permissive than CI — the blindness the
# target exists to remove.
test-web:
	cd web && go test ./... -count=1

# Conformance-test the SHIPPED formula-editor engine
# (web/internal/web/static/scripts/toml-engine.js) against Python tomllib over the live
# store formulas. This is the EXACT command the toml-conformance CI job runs, so
# `make conformance` matches the CI lane byte-for-byte (local<->CI parity). Needs node +
# python3.12 (tomllib) on PATH; it is a plain Node script, no build step. Only test-engine.js
# needs python; the others are node-only. The list and the CI job's steps are kept in the same
# order, and TestConformanceScripts_ListedEverywhere fails when they differ or name a missing script.
conformance:
	node web/conformance/test-engine.js .agentfactory/store/formulas
	node web/conformance/test-telemetry-banner.js
	node web/conformance/test-recovery-badge.js
	node web/conformance/test-settings.js
	node web/conformance/test-telemetry-panes.js
	node web/conformance/test-stopped-card.js
	node web/conformance/test-decisions.js

# The venv is rebuilt only when py/requirements.txt changes (marker file
# guards re-install on every test run). Fails fast with a clear message if
# python3.12 is missing — install.go enforces 3.12 at runtime, so anything
# else is wasted work.
$(VENV_MARKER): $(PY_REQS)
	@command -v $(PYTHON) >/dev/null 2>&1 || { echo "ERROR: $(PYTHON) not found on PATH (required for integration tests; the Python MCP server needs Python 3.12.x)"; exit 1; }
	@rm -rf $(VENV)
	$(PYTHON) -m venv $(VENV)
	$(VENV)/bin/pip install --quiet --require-hashes --only-binary :all: --disable-pip-version-check -r $(PY_REQS)
	@touch $(VENV_MARKER)

test-integration: $(VENV_MARKER)
	@mkdir -p $(AF_TEST_TMPDIR)
	PATH="$(CURDIR)/$(VENV)/bin:$$PATH" TMPDIR=$(AF_TEST_TMPDIR) GOTMPDIR=$(AF_TEST_TMPDIR) CGO_ENABLED=0 go test -tags=integration -timeout=7m -skip '^TestRemoteonlyGuardLiveDenyProbe$$' ./...
	@# The remote-only live deny probe runs on its own with -v: its nested-session leg only logs covered or
	@# uncovered, and the log of a passing test reaches the CI output only under -v.
	PATH="$(CURDIR)/$(VENV)/bin:$$PATH" TMPDIR=$(AF_TEST_TMPDIR) GOTMPDIR=$(AF_TEST_TMPDIR) CGO_ENABLED=0 go test -tags=integration -timeout=6m -v -run '^TestRemoteonlyGuardLiveDenyProbe$$' ./internal/cmd
	@# Issue #425 Phase 5A: the web console is a SEPARATE Go module (web/go.mod), so the root
	@# `go test ./...` above never descends into it. Run its integration tier explicitly — the only
	@# `cd web` precedent is build-webui above. The `//go:build integration` bridge test lives here
	@# (web/internal/server/bridge_integration_test.go) and t.Skips when docker is absent, so CI
	@# (which runs `make test-integration` without a guaranteed docker host) stays green.
	cd web && TMPDIR=$(AF_TEST_TMPDIR) GOTMPDIR=$(AF_TEST_TMPDIR) CGO_ENABLED=0 go test -tags=integration -timeout=5m ./...

INSTALLED ?=
VT_REV ?= $(shell git rev-parse HEAD 2>/dev/null)
VT_BASE ?= $(if $(INSTALLED),,$(shell git merge-base HEAD origin/main 2>/dev/null))
VT_SCRATCH ?=

verify-teardown: $(VENV_MARKER)
	@[ "$$(uname -s)" = Linux ] || { echo "verify-teardown: Linux only (it reads /proc)" >&2; exit 1; }
	@mkdir -p $(AF_TEST_TMPDIR)
	PATH="$(CURDIR)/$(VENV)/bin:$$PATH" TMPDIR=$(AF_TEST_TMPDIR) GOTMPDIR=$(AF_TEST_TMPDIR) CGO_ENABLED=0 \
	  go test -tags verifyteardown -count=1 -timeout=20m -v -run '^TestVerifyTeardown$$' ./internal/verifyteardown \
	  -args -vt.run -vt.rev='$(VT_REV)' -vt.base='$(VT_BASE)' -vt.installed='$(INSTALLED)' -vt.scratch='$(VT_SCRATCH)'

# Recompiles both Python hash locks from their tracked .in inputs. The issue-store lock is compiled
# first and is its own seed, so no pin moves unless an input forces it; the LiteLLM lock is then
# constrained to it. --no-reuse-hashes keeps the seeded lock from carrying over sdist hashes the
# fresh, wheel-only LiteLLM compile never sees, which would split one pin into two hash sets.
# The venv is throwaway, but both wheel caches live in LOCK_CACHE: hashing every published wheel
# downloads gigabytes that a re-run should not fetch again. LOCK_VENV is overridable and removed
# with rm -rf, so the recipe refuses any path whose last component is not af-lock-venv.
LOCK_COMPILE = CUSTOM_COMPILE_COMMAND="make lock" PIP_CACHE_DIR=$(LOCK_CACHE)/pip $(LOCK_VENV)/bin/pip-compile --quiet \
	--generate-hashes --allow-unsafe --strip-extras --no-reuse-hashes --cache-dir $(LOCK_CACHE)/pip-tools \
	--pip-args "--only-binary=:all:"

lock:
	@case "$(notdir $(LOCK_VENV))" in af-lock-venv) ;; *) echo "make lock: refusing LOCK_VENV=$(LOCK_VENV); its last path component must be af-lock-venv"; exit 1 ;; esac
	@command -v $(PYTHON) >/dev/null 2>&1 || { echo "make lock needs Python 3.12 (PYTHON=$(PYTHON) not found)"; exit 1; }
	@$(PYTHON) -c 'import sys; sys.exit(sys.version_info[:2] != (3, 12))' || { echo "make lock needs Python 3.12 (PYTHON=$(PYTHON) is not 3.12)"; exit 1; }
	rm -rf $(LOCK_VENV)
	$(PYTHON) -m venv $(LOCK_VENV)
	$(LOCK_VENV)/bin/pip install --quiet --require-hashes --only-binary :all: --disable-pip-version-check -r py/lock-tools.txt
	$(LOCK_COMPILE) --output-file=py/requirements.txt py/requirements.in
	$(LOCK_COMPILE) --output-file=py/litellm-requirements.txt py/litellm-requirements.in
	@# The lock hash lines carry no filename, so the sidecar is what lets a test prove offline that
	@# every pin has a wheel for both architectures. make's /bin/sh has no pipefail: a failed PyPI
	@# read shows up only as a hash missing from the sidecar, which the last check refuses.
	grep -ho 'sha256:[0-9a-f]\{64\}' py/requirements.txt py/litellm-requirements.txt | cut -d: -f2 | LC_ALL=C sort -u > $(LOCK_VENV)/lock-hashes
	sed -n 's/^\([A-Za-z0-9][A-Za-z0-9._-]*\)\(\[[^]]*\]\)\{0,1\}==\([^ ;\\]*\).*/\1 \3/p' py/requirements.txt py/litellm-requirements.txt \
		| LC_ALL=C sort -u | while read -r name version; do \
			curl -fsS --max-time 60 "https://pypi.org/pypi/$$name/$$version/json" | jq -r '.urls[] | .digests.sha256 + " " + .filename'; \
		done | grep -F -f $(LOCK_VENV)/lock-hashes | LC_ALL=C sort -u -k2,2 > py/lock-wheels.txt
	@missing=$$(cut -d' ' -f1 py/lock-wheels.txt | LC_ALL=C sort -u | comm -23 $(LOCK_VENV)/lock-hashes -); \
		if [ -n "$$missing" ]; then echo "$$missing"; echo "py/lock-wheels.txt has no filename for the lock hashes above"; exit 1; fi
	rm -rf $(LOCK_VENV)

check-formulas:
	@fail=0; for f in internal/cmd/install_formulas/*.formula.toml; do \
		name=$$(basename "$$f"); \
		if ! diff -q "$$f" ".agentfactory/store/formulas/$$name" > /dev/null 2>&1; then \
			echo "DRIFT: $$name"; fail=1; \
		fi; \
	done; \
	if [ "$$fail" = "0" ]; then echo "Formulas in sync"; else echo "ERROR: Formula drift detected between source and installed copies"; exit 1; fi

check-skills:
	@fail=0; for d in internal/cmd/install_skills/*/; do \
		name=$$(basename "$$d"); \
		if ! diff -rq "$$d" ".claude/skills/$$name" > /dev/null 2>&1; then \
			echo "DRIFT: skill $$name differs"; fail=1; \
		fi; \
	done; \
	if [ "$$fail" = "0" ]; then echo "Skills in sync"; else echo "ERROR: Skill drift detected between source and installed copies"; exit 1; fi

check-formula-skills:
	@mkdir -p $(AF_TEST_TMPDIR)
	@TMPDIR=$(AF_TEST_TMPDIR) GOTMPDIR=$(AF_TEST_TMPDIR) go test -run TestEmbeddedFormulaSkillsAvailable ./internal/cmd/

# Regeneration parity check (af-13234830 Phase 3 / six_sigma_gaps Gap 5): proves the
# committed role templates in internal/templates/roles/ match what regeneration
# produces from the current formulas. A forgotten `agent-gen-all.sh` run after editing
# a formula would otherwise ship stale agent-identity prose — e.g. a branch literal
# fixed in the formula but never propagated into the rendered template — silently
# breaking agents on a non-main (e.g. master) repo.
#
# This is the honest alternative to un-skipping formula_template_drift_test.go (whose
# chicken-and-egg skip is real: a brand-new formula has no committed template until
# agent-gen runs in a live factory). It is intentionally NOT a `go test` and NOT part
# of `make test`: agent-gen-all.sh is non-hermetic — it needs `af` on PATH, runs
# `af down --all`, and regenerates agent artifacts — so it MUST run from the main repo
# checkout, never a git worktree. Depends on `install` to put a fresh `af` on PATH.
check-regen: install
	PATH="$(HOME)/.local/bin:$$PATH" bash agent-gen-all.sh --no-build
	git diff --exit-code internal/templates/roles/

sync-skills:
	@for d in internal/cmd/install_skills/*/; do \
		name=$$(basename "$$d"); \
		mkdir -p ".claude/skills/$$name"; \
		cp -r "$$d"* ".claude/skills/$$name/"; \
	done
	@echo "Skills synced: source -> installed"

# Used by quickstart.sh install_af() — do not rename without updating quickstart.sh
sync-formulas:
	@for f in internal/cmd/install_formulas/*.formula.toml; do \
		name=$$(basename "$$f"); \
		cp "$$f" ".agentfactory/store/formulas/$$name"; \
	done
	@echo "Formulas synced: source → installed"
