# MOS NodeControl build, test and packaging.
#
#   make test           Go unit tests, shell tests, shellcheck, version and hygiene checks
#   make package        build everything and write dist/ (needs npm packages for the page)
#   make test-package   check what `make package` produced
#   make reproducible   build the release files twice and compare them
#   make clean          remove build output
#
# Everything the build writes stays inside this working tree (.cache, .tmp,
# agent/bin, page/dist, dist). Override ARCH=arm64 to cross-compile.

SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

MODULE  := github.com/StarlightDaemon/mos-nodecontrol
VERSION := $(shell tr -d '[:space:]' < VERSION)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
ARCH    ?= amd64
BIN_DIR := agent/bin/$(ARCH)
LDFLAGS := -s -w -X $(MODULE)/internal/version.Version=$(VERSION) -X $(MODULE)/internal/version.Commit=$(COMMIT)

export GOCACHE          ?= $(CURDIR)/.cache/go-build
export GOMODCACHE       ?= $(CURDIR)/.cache/gomod
export GOPATH           ?= $(CURDIR)/.cache/gopath
export npm_config_cache ?= $(CURDIR)/.cache/npm
export NC_TEST_TMP      ?= $(CURDIR)/.tmp
# Nothing a make target starts may open the LAN port or send discovery packets.
export NODECONTROL_LAN  := off

SHELL_FILES := functions tools/preflight.sh packaging/windows/install.sh.in packaging/build-release.sh packaging/reproducible.sh packaging/deb/prerm $(wildcard tests/*.sh)

.PHONY: help build build-agent build-page test test-go test-race test-shell test-artifact test-page lint lint-go lint-shell \
        check-version hygiene package test-package installer reproducible clean

help:
	@sed -n 's/^#   //p' Makefile | head -5

build: build-agent build-page

# Local qualification only. Keep this command out of package directories.
.PHONY: build-vmwatch-check
build-vmwatch-check:
	mkdir -p .tmp
	cd agent && CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -buildvcs=false \
	  -ldflags '-s -w' -o ../.tmp/nodecontrol-vmwatch-$(ARCH) ./cmd/nodecontrol-vmwatch

.PHONY: build-vmhook-check
build-vmhook-check:
	mkdir -p .tmp
	cd agent && CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -buildvcs=false \
	  -ldflags '-s -w' -o ../.tmp/nodecontrol-vmhook-$(ARCH) ./cmd/nodecontrol-vmhook

build-agent:
	mkdir -p $(BIN_DIR)
	cd agent && CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -buildvcs=false \
	  -ldflags '$(LDFLAGS)' -o ../$(BIN_DIR)/nodecontrold ./cmd/nodecontrold
	cd agent && CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -buildvcs=false \
	  -ldflags '$(LDFLAGS)' -o ../$(BIN_DIR)/nodecontrol-ctl ./cmd/nodecontrol-ctl

build-page:
	cd page && npm ci --no-audit --no-fund
	cd page && PLUGIN_VERSION=$(VERSION) npm run build

test: check-test-tmp lint check-version check-mos hygiene test-go test-shell test-runtime test-operator

# Unix socket paths are limited to 107 bytes, and the tests add up to 35
# bytes below NC_TEST_TMP. Stop at once with advice when the folder's path is
# too long, instead of failing in the middle of the run (OL-040).
NC_TEST_TMP_MAX := 72
.PHONY: check-test-tmp
check-test-tmp:
	@n=$$(printf %s '$(NC_TEST_TMP)' | wc -c); if [ "$$n" -gt $(NC_TEST_TMP_MAX) ]; then \
	  echo "The test folder path is $$n bytes long; the limit is $(NC_TEST_TMP_MAX), because tests create Unix sockets below it." >&2; \
	  echo "  NC_TEST_TMP=$(NC_TEST_TMP)" >&2; \
	  echo "Set NC_TEST_TMP to a shorter absolute folder that you own, for example one beside this working tree:" >&2; \
	  echo "  make $(MAKECMDGOALS) NC_TEST_TMP=/short/folder" >&2; \
	  exit 1; fi

test-go: check-test-tmp
	mkdir -p $(NC_TEST_TMP)
	cd agent && go test -count=1 ./...

# The race detector needs cgo, so it is a separate target.
test-race: check-test-tmp
	mkdir -p $(NC_TEST_TMP)
	cd agent && CGO_ENABLED=1 go test -race -count=1 ./...

# The shell tests drive the real agent binary, so build it first.
test-shell: check-test-tmp build-agent
	mkdir -p $(NC_TEST_TMP)
	bash tests/functions_test.sh
	bash tests/release_fallback_test.sh

.PHONY: test-operator
test-operator: check-test-tmp build-agent
	mkdir -p $(NC_TEST_TMP)
	cd agent && NC_TEST_CTL="$(CURDIR)/$(BIN_DIR)/nodecontrol-ctl" go test -count=1 -v ./internal/control -run '^TestGraphicalCommandsThroughCLI$$'

test-page:
	cd page && node tests/dashboard.mjs
	cd page && node tests/pairing.mjs
	cd page && node tests/metrics.mjs
	cd page && node tests/views.mjs
	cd page && node tests/widget.mjs
	cd page && node tests/activity.mjs
	cd page && node tests/longcode.mjs
	cd page && node tests/alerts.mjs
	cd page && node tests/longrange.mjs
	cd page && node tests/versions.mjs
	cd page && node tests/mobile.mjs
	cd page && node tests/servers.mjs
	cd page && node tests/subtabs.mjs
	cd page && node tests/copytext.mjs
	cd page && node tests/pools.mjs
	cd page && node tests/autolock.mjs
	cd page && node tests/control.mjs
	cd page && node tests/moveplan.mjs
	cd page && node tests/naming.mjs
	cd page && node tests/pagereload.mjs
	cd page && node tests/report.mjs
	cd page && node tests/alertsgrace.mjs
	cd page && node tests/storage.mjs
	cd page && node tests/links.mjs
	cd page && node tests/tags.mjs
	cd page && node tests/usage.mjs
	cd page && node tests/remote.mjs
	cd page && node tests/rolling.mjs
	cd page && node tests/wake.mjs
	cd page && node tests/deploy.mjs
	cd page && node tests/terminal.mjs
	cd page && node tests/startfailure.mjs
	cd page && node tests/pagenames.mjs
	cd page && node tests/keepon.mjs
	cd page && node tests/ratelimit.mjs
	cd page && node tests/moveagain.mjs
	cd page && node tests/needsresume.mjs
	cd page && node tests/vmcheck.mjs
	cd page && node tests/dockercheck.mjs
	cd page && node tests/network-labels.mjs
	cd page && node tests/lxc-storage.mjs
	cd page && node tests/storage-protection.mjs
	cd page && node tests/return-route.mjs
	cd page && node tests/host-preparation.mjs

.PHONY: test-runtime
test-runtime: check-test-tmp
	mkdir -p $(NC_TEST_TMP)
	python3 -I -B tests/runtime_test.py
	python3 -I -B tests/folders_test.py
	python3 -I -B tests/installer_test.py
	python3 -I -B tests/provision_test.py
	python3 -I -B tests/provision_notes_test.py
	python3 -I -B tests/startfailure_test.py
	python3 -I -B tests/sharednet_test.py
	python3 -I -B tests/fences_test.py
	python3 -I -B tests/archive_refusals_test.py
	python3 -I -B tests/compose_plan_test.py

test-artifact:
	bash tests/artifact_metadata_test.sh

lint: lint-go lint-shell

lint-go:
	@test -z "$$(gofmt -l agent)" || { echo "gofmt needed on:"; gofmt -l agent; exit 1; }
	cd agent && go vet ./...

lint-shell:
	shellcheck -s bash $(SHELL_FILES)

check-version:
	bash tests/pluginconfig_test.sh

# The supported MOS versions are the one line in SUPPORTED_MOS; four files
# must name the same (OL-038). `make supported-mos` rewrites their lines.
.PHONY: check-mos supported-mos
check-mos: check-test-tmp
	python3 -I -B tools/supported-mos.py check
	mkdir -p $(NC_TEST_TMP)
	bash tests/supported_mos_test.sh

supported-mos:
	python3 -I -B tools/supported-mos.py write

hygiene:
	bash tests/hygiene.sh
	bash tests/archive_size_test.sh

package: build
	ARCH=$(ARCH) VERSION=$(VERSION) bash packaging/build-release.sh

# One-command installer (dist/install.sh) with the release archive embedded. Run after package.
installer:
	python3 -I -B packaging/build-installer.py
	bash -n dist/install.sh

test-package:
	ARCH=$(ARCH) VERSION=$(VERSION) bash tests/package_test.sh
	ARCH=$(ARCH) VERSION=$(VERSION) bash tests/package_arch_test.sh

# Two builds of the same source, the second from nothing, must give the same
# bytes (OL-021). Leaves the second build in dist/.
reproducible:
	ARCH=$(ARCH) bash packaging/reproducible.sh

clean:
	rm -rf agent/bin page/dist dist .tmp
