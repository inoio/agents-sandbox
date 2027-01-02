.PHONY: build build-release build-release-all build-darwin-check bootstrap test test-uncached test-changed fuzz test-race test-integration test-msb test-msb-startup test-msb-sdk test-msb-cold test-msb-startup-cold test-msb-journeys msb-reuse-root compile-all compile-changed vulncheck deadcode deadcode-test mutation modelsdev-catalogue coverage coverage-junit coverage-patch coverage-patch-changed coverage-patch-test quiet-run-test check-base-merge check-base-merge-test fetch-base-test lint lint-changed actionlint fmt fmt-changed validate-fmt validate-fmt-changed run cleanup-branches cleanup-branches-test surface-sweep-test journeys-summary-test test-scrubbed test-hermetic test-hermetic-sentinel envelope-test check check-test verify print-check-targets check-local-changes check-branch-changes check-selected devtool-harness-test changed-files-test changed-packages-test changed-targets-test devtool-test with-run-lock-test changelog-presence all clean install-bash-completion install-head install-head-and-bash-completion upgrade-deps docs-diagrams docs-linkcheck docs-linkcheck-test ci-guards-check ci-guards-check-test changelog-check changelog-check-test changelog-checker-test enqueue-pr-test pr-review-gate-test pr-review-state-test request-coderabbit-test wait-for-review-test wait-for-greptile-test backport-audit-test open-backport-pr-test scheduled-failure-test new-changelog-fragment-test event-base-test classify-changes-test wait-for-checks-test brain-check brain-check-test shellcheck shell-portability shell-portability-test docs-serve

# BASE can be any valid Git branch name, including Make expression syntax.
# GNU Make auto-exports command-line variables and expands recursive values
# before a later unexport directive is parsed, so unexport it before any
# parse-time expansion can evaluate it. Recipes that consume BASE read and
# shell-quote its unexpanded value explicitly.
unexport BASE

.DEFAULT_GOAL := build

VERSION ?= dev

GOOS ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)
ZIG_TARGET ?=
PLANTUML ?= plantuml
# keep in sync with versions in .agents-sandbox/Dockerfile
GO_VERSION = $(shell cat .go-version)
GOLANGCI_LINT_VERSION = 2.16.0
ZIG_VERSION ?= 0.17.1
# zig's install root (the dir holding lib/libc/...), following a symlink to the binary so
# it resolves whether zig is reached via ~/.local/bin or the ~/.local/zig install-root
# symlink. Empty when zig is absent. Assumes a flat tarball layout: the binary's directory
# is the libc root. A package-manager layout (Homebrew: bin/ and lib/ siblings) is not
# resolved and the stub probe below will miss — see specs/release/darwin-cross-compile.md.
ZIG_ROOT = $(shell f="$$(command -v zig)"; [ -n "$$f" ] || exit 0; cd "$$(dirname "$$f")" 2>/dev/null || exit 0; t="$$(readlink "$$f" 2>/dev/null || true)"; if [ -n "$$t" ]; then cd "$$(dirname "$$t")" 2>/dev/null || exit 0; fi; pwd -P)
# Realpath of the bootstrap-managed zig install root, or empty when absent. Lets
# the recipe tell the managed zig apart from one PATH resolves to elsewhere.
ZIG_MANAGED_ROOT = $(shell cd "$$HOME/.local/zig" 2>/dev/null && pwd -P)
GOTESTSUM_VERSION = 1.13.0
GOVULNCHECK_VERSION = v1.11.0
ACTIONLINT_VERSION = v1.7.12
GOMUTANTS_VERSION = v0.7.5
DEADCODE_VERSION = v0.54.0
# Per-binary cap for the unit suite: a wedged test panics with a stack dump
# instead of blocking for go test's default 10m. Override for a slow machine.
TEST_TIMEOUT ?= 5m
# Bounded concurrency for the docker/VM-dependent tiers' parallel stages; both suites are
# otherwise serial across their top-level tests. test-integration uses
# INTEGRATION_PARALLEL. test-msb's limit on parallel harnesses is the host's
# free-memory heuristic (test/msb/driver) capped by its memory-gated slot pool,
# so a bare `go test -tags msb` cannot start a VM per harness; set
# MSB_PARALLEL to a count to override the memory-derived upper bound.
INTEGRATION_PARALLEL ?= 4
# Per-binary cap for the integration suite. The default mirrors the intent of
# the unit suite's cap; the serialized podman job raises it, since serializing
# the image builds lengthens the one binary that dominates the run.
INTEGRATION_TIMEOUT ?= 60m
MSB_PARALLEL ?=
# The msb suite targets select the suite and the cache only; the host-vs-sandbox
# tuning lives in the environment (AGENTS_SANDBOX_MSB_PARALLEL, ..._VM_CPUS,
# ..._TIMEOUT_FACTOR, and the readiness ceilings). The dev VM's
# .agents-sandbox/env carries the nested preset and a host run leaves them unset.
# Only an explicit MSB_PARALLEL is forwarded — an empty assignment would clobber
# the environment's value.
MSB_PARALLEL_ENV = $(if $(MSB_PARALLEL),AGENTS_SANDBOX_MSB_PARALLEL=$(MSB_PARALLEL))
MSB_STARTUP_PACKAGES := ./test/msb/startup/...
MSB_SDK_PACKAGES := ./internal/sandbox/msb/...
# Narrow test-msb, test-msb-startup, test-msb-sdk, and test-integration to tests
# matching TEST (a Go -run regexp, e.g. TEST='^TestName$'); unset runs the whole suite.
TEST_RUN = $(if $(TEST),-run '$(value TEST)')
# Every resource-bound recipe runs under this lock, which lives in the
# checkout's git common directory: a host run and an in-sandbox run of the same
# checkout name the same file and cannot start VMs, sweep mutants, or build
# docker images at the same time. It is a make variable rather than RUN_LOCK so
# it cannot shadow the wrapper's RUN_LOCK path override.
RUN_LOCK_SCRIPT := scripts/with-run-lock.sh
# Standing root for the caching `test-msb`. Two constraints: it must stay short
# enough for microsandbox's derived sandbox control socket (see
# test/msb/driver/root_test.go — the smoke root must be under 30 bytes),
# and it must live on a real disk, because the suite caches 10+ GiB of runner
# images here. /tmp is a RAM-backed tmpfs where systemd mounts it as one, and
# /var/tmp often is too; a tmpfs root either exhausts at the largest runner
# image ("Disk quota exceeded") or silently spends 14+ GiB of RAM. /opt is
# disk-backed on Linux and macOS. `msb-reuse-root` creates it as your user where
# the parent is writable; otherwise run the one-time command it prints:
#   sudo install -d -o "$USER" -g "$USER" -m 0755 /opt/asb-reuse
# Remove it to start fresh.
MSB_REUSE_ROOT ?= /opt/asb-reuse
# Cap the standing root's cache and per-run state. A reused root never
# native-prunes its image cache, so a rebuilt runner image leaves superseded
# data behind; a run that starts over this budget resets the microsandbox home
# and the per-run state and pays a cold run. Keep it above the startup suite's
# steady state (the runtime, the whole runner-image set, and the per-agent
# volumes) or every run resets; unset disables the reset. See
# .operator-shared/specs/testing/msb/harness-smoke-tests.md.
MSB_DISK_BUDGET ?= 30G
# The msb suites need KVM and a docker daemon; they run on a KVM host or in a
# nested-virt development VM. Never run by CI.
# The SDK's microsandbox_ffi_path tag swaps its //go:embed for reading the FFI
# library from $MICROSANDBOX_FFI_PATH at runtime. The unit and integration
# suites reach the SDK only through seams, so they never read that path and need
# no env var — the ~36 MB library simply leaves the test binary. The msb-tagged
# tests keep the embed: they are the tests that load it.
NO_EMBEDDED_FFI_TAG = microsandbox_ffi_path
# Trim the checkout path out of compiled packages so the Go build cache keys
# them by content, not location: a fresh worktree then reuses the export data
# golangci-lint and `go test` load instead of recompiling the module and its test
# variants. Every check/verify-path target uses it, or they compile separate
# cache variants of every dependency. `build`/`run` stay untrimmed so the dev
# binary keeps absolute debug paths, which costs a second, untrimmed variant.
GOFLAGS_TRIMPATH = GOFLAGS="-trimpath$(if $(GOFLAGS), $(GOFLAGS))"

ARTIFACT = agents-sandbox-$(GOOS)-$(GOARCH)
RELEASE_TARGETS = \
	linux/amd64/x86_64-linux-gnu.2.28 \
	linux/arm64/aarch64-linux-gnu.2.28 \
	darwin/arm64/aarch64-macos.11.0-none

build:
	CGO_ENABLED=1 go build -ldflags "-X main.version=$(VERSION)" -o agents-sandbox ./cmd/agents-sandbox

build-release: export CC=zig cc -target $(ZIG_TARGET)
build-release: export CXX=zig c++ -target $(ZIG_TARGET)

build-release:
	@test -n "$(ZIG_TARGET)" || { echo "ZIG_TARGET is required (e.g. x86_64-linux-gnu)"; exit 1; }
	@echo "building $(ARTIFACT) (zig target: $(ZIG_TARGET))"
# On linux, the Go linker's -s only strips its own output; zig's external linker
# keeps .symtab and DWARF unless -s reaches it too. The darwin arm already gets
# -Wl,-S -Wl,-x from the Go linker, and ld64 keeps the dynamic symtab it needs.
ifeq ($(GOOS),darwin)
	@command -v zig >/dev/null 2>&1 || { echo "zig not found on PATH; run 'make bootstrap', then put \$$HOME/.local/bin on PATH"; exit 1; }
	CGO_ENABLED=1 GOOS=$(GOOS) GOARCH=$(GOARCH) \
	    CGO_CFLAGS="-isystem $(ZIG_ROOT)/lib/libc/include/any-darwin-any" \
	    CGO_LDFLAGS="-F $(ZIG_ROOT)/lib/libc/darwin/System/Library/Frameworks -L $(ZIG_ROOT)/lib/libc/darwin/usr/lib -Wl,-undefined,dynamic_lookup" \
	    go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$(VERSION)" -o $(ARTIFACT) ./cmd/agents-sandbox
else
	CGO_ENABLED=1 GOOS=$(GOOS) GOARCH=$(GOARCH) \
	    go build -trimpath -buildvcs=false -ldflags "-s -w -extldflags=-s -X main.version=$(VERSION)" -o $(ARTIFACT) ./cmd/agents-sandbox
endif

build-release-all:
	@for t in $(RELEASE_TARGETS); do \
	    goos=$${t%/*/*}; rest=$${t#*/}; goarch=$${rest%/*}; zig=$${t##*/}; \
	    $(MAKE) build-release GOOS=$$goos GOARCH=$$goarch ZIG_TARGET=$$zig; \
	done

# Link the darwin target locally and in CI. The release job builds it only on a
# tag, so without this a darwin-only compile or link break surfaces months after
# the change. Needs zig and the macOS linker stubs
# (specs/release/darwin-cross-compile.md); deliberately outside `make check`,
# which must stay dependency-free.
build-darwin-check:
	$(MAKE) build-release GOOS=darwin GOARCH=arm64 ZIG_TARGET=aarch64-macos.11.0-none VERSION=dev
	rm -f agents-sandbox-darwin-arm64


# One-shot dev environment bootstrap: requires goenv; installs the pinned Go
# version, golangci-lint, and Zig (for cross-compilation). Idempotent. Zig lands
# in ~/.local/zig-<arch>-<os>-<version> with a stable ~/.local/zig install-root
# symlink, a ~/.local/bin/zig binary symlink, and the macOS cross-compile stubs
# baked in. A zig that PATH resolves to elsewhere is left untouched and reported.
bootstrap:
	@command -v goenv >/dev/null 2>&1 || { echo "goenv is required; see CONTRIBUTING.md"; exit 1; }
	@if goenv versions 2>/dev/null | grep -qw "$(GO_VERSION)"; then \
	    echo "go $(GO_VERSION) already installed"; \
	else \
	    goenv install "$(GO_VERSION)"; \
	fi
	goenv tools install "golangci-lint@v$(GOLANGCI_LINT_VERSION)"
	@MANAGED_ROOT='$(ZIG_MANAGED_ROOT)'; \
	ON_PATH_ROOT='$(ZIG_ROOT)'; \
	ZIG_ON_PATH="$$(command -v zig 2>/dev/null || true)"; \
	if [ -n "$$ZIG_ON_PATH" ] && [ "$$ON_PATH_ROOT" != "$$MANAGED_ROOT" ]; then \
	    echo "warning: zig resolves to $$ZIG_ON_PATH ($$(zig version 2>/dev/null || echo unknown)) outside the managed install $${HOME}/.local/zig; leaving it untouched" >&2; \
	    { [ ! -f "$$ON_PATH_ROOT/lib/libc/darwin/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation.tbd" ] \
	   || [ ! -f "$$ON_PATH_ROOT/lib/libc/darwin/System/Library/Frameworks/Security.framework/Security.tbd" ] \
	   || [ ! -f "$$ON_PATH_ROOT/lib/libc/darwin/usr/lib/libresolv.tbd" ]; } \
	 && echo "warning: no macOS cross-compile stubs found under $$ON_PATH_ROOT/lib/libc/darwin; a darwin build with this zig may fail to link CoreFoundation/Security/resolv" >&2; \
	    true; \
	else \
	    ZIG_MANAGED_VERSION=""; \
	    if [ -x "$${HOME}/.local/zig/zig" ]; then ZIG_MANAGED_VERSION="$$("$${HOME}/.local/zig/zig" version 2>/dev/null || true)"; fi; \
	    if [ "$$ZIG_MANAGED_VERSION" != "$(ZIG_VERSION)" ]; then \
	        case "$$(uname -m)" in aarch64|arm64) ZIG_ARCH=aarch64 ;; *) ZIG_ARCH=x86_64 ;; esac; \
	        case "$$(uname -s)" in Darwin) ZIG_OS=macos ;; *) ZIG_OS=linux ;; esac; \
	        ZIG_DIR=zig-$${ZIG_ARCH}-$${ZIG_OS}-$(ZIG_VERSION); \
	        mkdir -p "$${HOME}/.local" \
	     && curl -fsSL "https://ziglang.org/download/$(ZIG_VERSION)/$${ZIG_DIR}.tar.xz" -o /tmp/zig.tar.xz \
	     && tar -xf /tmp/zig.tar.xz -C "$${HOME}/.local" \
	     && rm /tmp/zig.tar.xz \
	     && ln -sfn "$${HOME}/.local/$${ZIG_DIR}" "$${HOME}/.local/zig" \
	     && echo "zig $(ZIG_VERSION) installed under $${HOME}/.local" \
	     || { echo "error: installing zig $(ZIG_VERSION) failed" >&2; exit 1; }; \
	    fi; \
	    mkdir -p "$${HOME}/.local/bin" \
	 && ln -sfn "$${HOME}/.local/zig/zig" "$${HOME}/.local/bin/zig" \
	 && echo "zig binary link ensured at $${HOME}/.local/bin/zig" \
	 || { echo "error: creating zig binary link failed" >&2; exit 1; }; \
	    ZIG_DARWIN="$${HOME}/.local/zig/lib/libc/darwin"; \
	    mkdir -p "$$ZIG_DARWIN/System/Library/Frameworks/CoreFoundation.framework" \
	             "$$ZIG_DARWIN/System/Library/Frameworks/Security.framework" \
	             "$$ZIG_DARWIN/usr/lib" \
	 && cp .github/stubs/CoreFoundation.tbd "$$ZIG_DARWIN/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation.tbd" \
	 && cp .github/stubs/Security.tbd "$$ZIG_DARWIN/System/Library/Frameworks/Security.framework/Security.tbd" \
	 && cp .github/stubs/libresolv.tbd "$$ZIG_DARWIN/usr/lib/libresolv.tbd" \
	 && echo "macOS cross-compile stubs ensured in $$ZIG_DARWIN" \
	 || { echo "error: installing zig stubs failed" >&2; exit 1; }; \
	    if [ -z "$$ZIG_ON_PATH" ]; then \
	        echo "note: 'zig' is not on PATH; add $${HOME}/.local/bin (managed zig: $${HOME}/.local/zig/zig)"; \
	    fi; \
	fi

# The sentinel installer reads AGENTS_SANDBOX_HERMETIC_SENTINEL in TestMain, before
# Go's test-cache log is active, so the variable is not part of the cache key: a
# cached PASS could stand in for a run that never pinned the seams. Force -count=1
# when the sentinel is requested, so the pass really runs.
TEST_COUNT = $(if $(AGENTS_SANDBOX_HERMETIC_SENTINEL),-count=1,)

# Package patterns for the test, compile, and coverage targets. The gate targets
# default to ./...; override PKGS for a scoped run (or use test-changed /
# compile-changed / coverage-patch-changed) so the build uses the same trimpath,
# FFI tag, CGO, and timeout flags as the gate instead of a bare go test.
PKGS ?= ./...

test:
	@./scripts/quiet-run.sh test env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) $(TEST_COUNT) $(PKGS)

test-uncached:
	@./scripts/quiet-run.sh test-uncached env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) -count=1 $(PKGS)

# Test only the Go packages a diff touches, using the same flags as test. The
# diff-gated check loops select this target; full test (and make check) remains
# the final gate.
test-changed:
	@packages="$$(./scripts/devtool.sh changed-packages $(base_option) --tags '$(NO_EMBEDDED_FFI_TAG)' $(MODE))" || exit $$?; \
	if [ -z "$$packages" ]; then echo "test-changed: no changed Go packages"; exit 0; fi; \
	echo "test-changed:" $$packages; \
	./scripts/quiet-run.sh test-changed env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) $(TEST_COUNT) $$packages

# Race-detector run across the module. The launcher runs concurrent state
# transactions, legacy-volume copy campaigns, daemon health polling, and
# watchers, so a data race is a real bug; kept out of `test`/`check` because
# it is substantially slower.
test-race:
	@./scripts/quiet-run.sh test-race env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -race $(PKGS)

# Drive the fuzz targets with generated input for a bounded time per target.
# The seed corpus (and any committed crasher) already runs as part of `make
# test`, so this only explores new inputs; it needs no network and no VM.
# Targets are discovered from the test sources because `go test -fuzz` refuses
# to run against more than one package at once and accepts exactly one target
# per run, so a package's targets are enumerated and each runs on its own. A
# failing target does not stop the others. FUZZPKG=<package path> narrows the
# run to one package and FUZZTARGET=<func name> to one target (alone, or within
# FUZZPKG), which is how CI splits the work: one job per target, so a package
# with several targets does not multiply a single job's budget. A narrowed run
# that matches nothing fails loudly rather than reading as a green sweep.
FUZZTIME ?= 30s
FUZZPKG ?=
FUZZTARGET ?=
fuzz:
	@pkgs=$$(grep -rl '^func Fuzz' --include='*_test.go' internal cmd test | xargs -n1 dirname | sort -u); \
	if [ -n "$(FUZZPKG)" ]; then pkgs=$$(printf '%s\n' "$$pkgs" | grep -x -F "$(FUZZPKG)" || true); fi; \
	if [ -z "$$pkgs" ]; then echo "no fuzz targets found for FUZZPKG='$(FUZZPKG)'"; exit 1; fi; \
	status=0; matched=0; \
	for pkg in $$pkgs; do \
		targets=$$(grep -rhoE '^func Fuzz[A-Za-z0-9_]+' --include='*_test.go' "$$pkg" | awk '{print $$2}' | sort -u); \
		if [ -n "$(FUZZTARGET)" ]; then targets=$$(printf '%s\n' "$$targets" | grep -x -F "$(FUZZTARGET)" || true); fi; \
		for target in $$targets; do \
			matched=$$((matched + 1)); \
			./scripts/quiet-run.sh "fuzz $$pkg $$target" env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -run='^$$' -fuzz="^$$target$$" -fuzztime=$(FUZZTIME) "./$$pkg" || status=1; \
		done; \
	done; \
	if [ -n "$(FUZZTARGET)" ] && [ "$$matched" -eq 0 ]; then echo "no fuzz target found for FUZZTARGET='$(FUZZTARGET)'"; exit 1; fi; \
	exit $$status

# Integration tests across the module: the RenderDockerfile docker-build tests
# in internal/sandbox/image and the real Docker-daemon delegation tests in
# internal/sandbox/docker. Excluded from `test`/`check` via the `integration`
# build tag. Requires a working docker daemon and network access (base image
# pulls, agent installs, registry round-trips). The parallel image builds are
# disk- and CPU-heavy and share the docker daemon with the msb suite, so the
# target takes the shared run lock.
test-integration:
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go test -tags 'integration $(NO_EMBEDDED_FFI_TAG)' -timeout $(INTEGRATION_TIMEOUT) -count=1 -parallel $(INTEGRATION_PARALLEL) $(TEST_RUN) $(PKGS)

# Harness smoke tests plus the real-client msb tests: start every registered
# harness to its TUI in a real microsandbox VM, and drive the real SDK client
# against the host runtime. Needs /dev/kvm, a docker daemon, and network, and
# runs on a KVM host or a nested-virt sandbox; excluded from test/check via the
# `msb` build tag. These keep the embedded native library: they are the tests
# that actually load it.
#
# Ensure the standing reuse root exists before `test-msb` runs. Without it the
# suite either fails deep in the image prebuild (a tmpfs root) or hits a bare
# permission error. Created as the current user where the parent allows it; on a
# stock host /opt is root-owned, so print the one-time command instead.
msb-reuse-root:
	@mkdir -p "$(MSB_REUSE_ROOT)" 2>/dev/null || { \
		printf '%s\n' \
			"error: cannot create $(MSB_REUSE_ROOT)." \
			"Create it once on a short, disk-backed path (not tmpfs):" \
			"  sudo install -d -o \"$$(id -un)\" -g \"$$(id -gn)\" -m 0755 $(MSB_REUSE_ROOT)" >&2; \
		exit 1; \
	}

# test-msb reuses a standing microsandbox home and smoke root, so the multi-GB
# `docker save | msb ImageLoad` transfer and the docker layers are paid once and
# each agent's runner image is rebuilt in place under one tag. The home outlives
# the run, so remove $(MSB_REUSE_ROOT) to start fresh, and a reused home is held
# under a lock so a second run waits rather than racing. Add -v for timings.
#
# test-msb-startup runs only the harness smoke tests, test-msb-sdk only the
# real-client msb tests, and test-msb both (serialized with -p 1, since each
# package starts its own VMs).
test-msb-startup: msb-reuse-root
	AGENTS_SANDBOX_SMOKE_ROOT=$(MSB_REUSE_ROOT)/smoke \
	AGENTS_SANDBOX_MSB_TEST_HOME=$(MSB_REUSE_ROOT)/msb \
	AGENTS_SANDBOX_MSB_DISK_BUDGET=$(MSB_DISK_BUDGET) \
	$(MSB_PARALLEL_ENV) \
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go test -tags msb -timeout 60m -count=1 $(TEST_RUN) $(MSB_STARTUP_PACKAGES)

test-msb-sdk: msb-reuse-root
	AGENTS_SANDBOX_SMOKE_ROOT=$(MSB_REUSE_ROOT)/smoke \
	AGENTS_SANDBOX_MSB_TEST_HOME=$(MSB_REUSE_ROOT)/msb \
	AGENTS_SANDBOX_MSB_DISK_BUDGET=$(MSB_DISK_BUDGET) \
	$(MSB_PARALLEL_ENV) \
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go test -tags msb -timeout 60m -count=1 $(TEST_RUN) $(MSB_SDK_PACKAGES)

test-msb: msb-reuse-root
	AGENTS_SANDBOX_SMOKE_ROOT=$(MSB_REUSE_ROOT)/smoke \
	AGENTS_SANDBOX_MSB_TEST_HOME=$(MSB_REUSE_ROOT)/msb \
	AGENTS_SANDBOX_MSB_DISK_BUDGET=$(MSB_DISK_BUDGET) \
	$(MSB_PARALLEL_ENV) \
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go test -tags msb -p 1 -timeout 60m -count=1 $(TEST_RUN) $(MSB_STARTUP_PACKAGES) $(MSB_SDK_PACKAGES)

# Like test-msb, but on a fresh, isolated microsandbox home that caches nothing
# between runs. It forces the reuse variables unset, so an exported
# AGENTS_SANDBOX_SMOKE_ROOT or AGENTS_SANDBOX_MSB_TEST_HOME cannot turn it into a
# caching run. It still creates its fresh root under the disk-backed
# $(MSB_REUSE_ROOT) via AGENTS_SANDBOX_MSB_ROOT_BASE, because the fresh root holds
# the same 10+ GiB of runner images a tmpfs /tmp cannot. The suite removes the
# runner images it built (and its temp root),
# untagging only the leaf so the classic builder's layer cache survives, so a
# cold run leaves no tagged runner image. test-msb-startup-cold is the same for
# the startup suite alone.
test-msb-cold: msb-reuse-root
	AGENTS_SANDBOX_SMOKE_ROOT= AGENTS_SANDBOX_MSB_TEST_HOME= AGENTS_SANDBOX_MSB_ROOT_BASE=$(MSB_REUSE_ROOT) \
	$(MSB_PARALLEL_ENV) \
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go test -tags msb -p 1 -timeout 60m -count=1 $(MSB_STARTUP_PACKAGES) $(MSB_SDK_PACKAGES)

test-msb-startup-cold: msb-reuse-root
	AGENTS_SANDBOX_SMOKE_ROOT= AGENTS_SANDBOX_MSB_TEST_HOME= AGENTS_SANDBOX_MSB_ROOT_BASE=$(MSB_REUSE_ROOT) \
	$(MSB_PARALLEL_ENV) \
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go test -tags msb -timeout 60m -count=1 $(MSB_STARTUP_PACKAGES)

# The harness-journey acceptance suite: drives full user journeys (v1: learn
# mode on opencode2) through real harnesses in real VMs, beyond the startup
# smoke's "the TUI came up" gate. It shares test-msb's standing reuse root and
# image cache through AGENTS_SANDBOX_SMOKE_ROOT (so a journey's budget only
# absorbs its VM start), and the shared reuse lock serializes the two targets;
# it does not read AGENTS_SANDBOX_MSB_TEST_HOME, the internal/sandbox/msb
# runtime's reuse home. Needs KVM and docker; runs on a KVM host or a
# nested-virt sandbox; excluded from test/check via the `msb` build tag. See
# .operator-shared/specs/testing/msb/msb-journeys.md.
# JOURNEY and HARNESS narrow test-msb-journeys to TestHarnessJourneys/<journey>/<harness>
# (each an exact name; either may be left out); SHARD narrows it to one harness
# group from the suite's HarnessGroups table (empty runs every harness). The
# suite prebuilds only those cells' images. JOURNEYS_JSON names the file to
# write the run's test2json stream to, which devtool journeys-summary renders;
# leave it unset for a local run that only wants the readable output.
JOURNEYS_RUN = $(if $(JOURNEY)$(HARNESS),-run 'TestHarnessJourneys/^$(or $(JOURNEY),.*)$$/^$(or $(HARNESS),.*)$$')
JOURNEYS_JSON ?=

test-msb-journeys: msb-reuse-root
	@format=pkgname-and-test-fails; \
	if [ -t 1 ]; then format=testdox; fi; \
	AGENTS_SANDBOX_SMOKE_ROOT=$(MSB_REUSE_ROOT)/smoke \
	AGENTS_SANDBOX_MSB_DISK_BUDGET=$(MSB_DISK_BUDGET) \
	AGENTS_SANDBOX_JOURNEYS_JOURNEY=$(JOURNEY) AGENTS_SANDBOX_JOURNEYS_HARNESS=$(HARNESS) \
	AGENTS_SANDBOX_JOURNEYS_SHARD=$(SHARD) \
	$(MSB_PARALLEL_ENV) \
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go run gotest.tools/gotestsum@v$(GOTESTSUM_VERSION) \
		$(if $(JOURNEYS_JSON),--jsonfile "$(JOURNEYS_JSON)") --format "$$format" -- \
		-tags msb -timeout 60m -count=1 $(JOURNEYS_RUN) ./test/msb/journeys/...

# Compile every test binary including build-tagged files (`//go:build
# integration`, `//go:build msb`) so a regression that only breaks tagged code
# is caught without a docker daemon or VM. `-run=^$` matches no test. Keep the
# tag set identical to the lint target's `--build-tags`: the cache is keyed by
# the resolved file set, so this then reuses the packages test and lint already
# compiled instead of compiling a third variant of the module. The embedded-FFI
# variant is the msb suite's (see NO_EMBEDDED_FFI_TAG).
compile-all:
	@./scripts/quiet-run.sh compile-all env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags 'integration msb microsandbox_ffi_path' -run='^$$' $(PKGS)

# Compile only the changed packages with the same tag set as compile-all, for
# the diff-gated fast loop.
compile-changed:
	@packages="$$(./scripts/devtool.sh changed-packages $(base_option) --tags 'integration msb microsandbox_ffi_path' $(MODE))" || exit $$?; \
	if [ -z "$$packages" ]; then echo "compile-changed: no changed Go packages"; exit 0; fi; \
	echo "compile-changed:" $$packages; \
	./scripts/quiet-run.sh compile-changed env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags 'integration msb microsandbox_ffi_path' -run='^$$' $$packages

# Scan the module for reachable vulnerabilities against the Go vulnerability
# database. Needs network access on first run (and to refresh the DB); exits
# non-zero when a reachable vulnerability is found.
vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Fail when production code is unreachable from any main package and carries no
# reason-bearing //deadcode:ignore marker. deadcode always exits 0, so
# devtool check-deadcode decides the verdict; a failed analysis is a hard error,
# never a silent pass. Analyses the host's own GOOS, once per build-tag
# configuration. See the specs/ci/quality-gates contract in .operator-shared/.
#   make deadcode
#   make deadcode PKG=./cmd/...         # inspection only; stale markers not checked
#   make deadcode TAGS=integration      # one configuration instead of the matrix
deadcode:
	$(GOFLAGS_TRIMPATH) DEADCODE_VERSION='$(DEADCODE_VERSION)' PKG='$(PKG)' $(if $(TAGS),TAGS='$(TAGS)',) ./scripts/devtool.sh check-deadcode

# Test the dead-code gate command and its harness (fixtures only: never runs deadcode).
deadcode-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./internal/devtool/deadcodecheck
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run Deadcode

# Mutation testing: mutate the code and check whether the tests notice. Run on
# demand (at release time) and as an advisory CI signal, never as a gate — a
# full run takes minutes per package and a survivor needs human triage, so it
# stays out of check/verify and is never a required CI check (the `mutation`
# workflow runs it on every code-changing PR). By default it mutates
# only lines changed since the last release tag; FULL=1 runs every mutant and
# PKG picks the package(s). Its workers saturate the CPUs and its memory cap
# multiplies across them, so it takes the shared run lock and cannot overlap an
# msb suite or integration run on the same checkout.
#   make mutation                        # whole module, lines changed since the last tag
#   make mutation PKG=./internal/foo     # one package, changed lines
#   make mutation FULL=1                 # whole module, all lines (slow)
#   make mutation ANNOTATIONS=github     # also print ::warning:: annotations (CI only)
#   make mutation MEMORY_CAP=off         # no per-mutant memory cap, one worker per CPU
PKG   ?= ./...
TAGS  ?=
SINCE ?= $(shell git describe --tags --abbrev=0)
FULL  ?=
# Empty by default, so a plain `make mutation` prints no workflow commands. The
# `mutation` CI workflow sets ANNOTATIONS=github so each survivor lands on the
# PR's diff; locally that output is just noise, hence the opt-in.
ANNOTATIONS ?=
# Caps each mutant's build or test process group (gomutants --memory-cap): a
# group over it is killed and its mutant reads TIMED OUT. `off` disables it.
MEMORY_CAP ?= 2GiB
# Parallel mutant workers (gomutants --workers). The cap bounds one worker, not
# their sum, so the default keeps WORKERS x MEMORY_CAP below the memory the
# process may use (MemTotal, or the lowest cgroup v2 memory.max of its cgroup
# and the ancestors it can see) with one cap's worth left for the uncapped
# coverage and baseline runs: three workers in the agent VM (MemTotal about
# 7.8 GiB), one per CPU on a large host. It stays empty (one worker per CPU)
# when the cap is not whole GiB or the memory cannot be read (macOS).
MEMORY_GIB := $(shell { awk '/^MemTotal:/ { printf "%.0f\n", $$2 * 1024 }' /proc/meminfo; \
	cgroup=$$(sed -n 's/^0:://p' /proc/self/cgroup); \
	while [ "$${cgroup#/}" != "$$cgroup" ] && [ "$$cgroup" != / ]; do \
		cat "/sys/fs/cgroup$$cgroup/memory.max"; cgroup=$${cgroup%/*}; done; \
	cat /sys/fs/cgroup/memory.max; } 2>/dev/null | \
	awk '/^[0-9]+$$/ && (lowest == "" || $$1 < lowest) { lowest = $$1 } \
	END { if (lowest != "") print int((lowest + 536870912) / 1073741824) }')
MEMORY_CAP_GIB = $(filter-out 0,$(shell echo '$(MEMORY_CAP)' | sed -n 's/^0*\([1-9][0-9]*\)GiB$$/\1/p'))
WORKERS ?= $(if $(and $(MEMORY_GIB),$(MEMORY_CAP_GIB)),$(shell \
	workers=$$(( $(MEMORY_GIB) / $(MEMORY_CAP_GIB) - 1 )); cpus=$$(getconf _NPROCESSORS_ONLN); \
	if [ "$$workers" -gt "$$cpus" ]; then workers=$$cpus; fi; \
	if [ "$$workers" -lt 1 ]; then workers=1; fi; \
	echo "$$workers"))
# Refresh the pinned models.dev catalogue the strict transfer policies read. It
# fetches https://models.dev/api.json; commit the regenerated file.
modelsdev-catalogue:
	go run ./internal/modelsdev/gen -out internal/modelsdev/data/catalogue.json

mutation:
	@test -n "$(FULL)" || test -n "$(SINCE)" || { \
		echo "make mutation: cannot resolve a release tag; pass SINCE=<ref> or FULL=1"; exit 1; }
	CGO_ENABLED=1 $(RUN_LOCK_SCRIPT) go run github.com/gomutants/gomutants@$(GOMUTANTS_VERSION) \
		--detect-equivalent \
		--memory-cap $(MEMORY_CAP) \
		$(if $(WORKERS),--workers $(WORKERS)) \
		$(if $(ANNOTATIONS),--annotations $(ANNOTATIONS)) \
		$(if $(FULL),,--changed-since $(SINCE)) \
		$(PKG)

coverage:
	@./scripts/quiet-run.sh coverage env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) -coverprofile=coverage.out $(PKGS)
	go tool cover -func=coverage.out | tail -1

# Run the default coverage profile and fail on any uncovered added Go line in
# the branch diff against BASE (default: origin/main). This mirrors CI's
# per-package patch coverage and .codecov.yml ignores; bring the branch up to
# date with BASE first so the local diff matches Codecov's merged tree, and
# commit changes to Go files, .codecov.yml, and go.mod so the profile, config,
# and BASE...HEAD diff describe the same tree.
#
# Read BASE's unexpanded value with $(value ...) and quote it as a shell word,
# so `$` stays literal and the value remains data.
SINGLE_QUOTE := '
shell_quote = '$(subst $(SINGLE_QUOTE),$(SINGLE_QUOTE)\$(SINGLE_QUOTE)$(SINGLE_QUOTE),$(1))'
base_arg = $(if $(value BASE),$(value BASE),origin/main)
base_option = $(if $(value BASE),--base $(call shell_quote,$(value BASE)))
base_assignment = $(if $(value BASE),BASE=$(call shell_quote,$(value BASE)))

coverage-patch:
	@./scripts/devtool.sh coverage-patch --check-clean
	@./scripts/quiet-run.sh coverage-patch env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) -coverprofile=coverage.out $(PKGS)
	go tool cover -func=coverage.out | tail -1
	./scripts/devtool.sh coverage-patch --profile coverage.out --base $(call shell_quote,$(base_arg))

# Patch coverage for the changed Go packages only, for the inner loop. Full
# coverage-patch remains the final-checkout proof; this target skips the suite
# entirely when the diff changes no Go package. Resolve and fetch the base once
# and pass the pinned commit to both package selection and the coverage check.
# A changed module input falls back to the full ./... selection, matching
# changed-packages; an unresolvable base fails before running the suite.
coverage-patch-changed:
	@./scripts/devtool.sh coverage-patch --check-clean
	@base="$$(./scripts/devtool.sh coverage-patch --resolve-base --base $(call shell_quote,$(base_arg)))" || { \
		status=$$?; \
		echo "coverage-patch-changed: base resolution failed" >&2; \
		exit $$status; \
	}; \
	packages="$$(./scripts/devtool.sh changed-packages --base "$$base" --tags '$(NO_EMBEDDED_FFI_TAG)' branch)" || exit $$?; \
	if [ -z "$$packages" ]; then echo "coverage-patch-changed: no changed Go packages"; exit 0; fi; \
	echo "coverage-patch-changed:" $$packages; \
	./scripts/quiet-run.sh coverage-patch env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) -coverprofile=coverage.out $$packages || exit $$?; \
	go tool cover -func=coverage.out | tail -1 || exit $$?; \
	./scripts/devtool.sh coverage-patch --profile coverage.out --base "$$base"

# Test the quiet-run wrapper and its recipe wiring (fixtures only).
quiet-run-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run QuietRun

# Test the patch-coverage command and its harness (fixtures only).
coverage-patch-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./internal/devtool/coveragepatch
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run CoveragePatch

# Verify HEAD merges with BASE (default: origin/main) and the merged tree
# compiles; catch semantic breaks that merge cleanly.
check-base-merge:
	./scripts/devtool.sh check-base-merge $(call shell_quote,$(base_arg))

# Test the base-merge preflight and its harness (fixtures only: never touches this repo).
check-base-merge-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./internal/devtool/basemerge
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run CheckBaseMerge

# Test the hooks-disabled base-branch fetch helper (fixtures only: never touches this repo).
fetch-base-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run FetchBase

# Single test run that also emits JUnit XML (junit.xml) for Codecov Test Analytics.
coverage-junit:
	@./scripts/quiet-run.sh coverage-junit env $(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go run gotest.tools/gotestsum@v$(GOTESTSUM_VERSION) --junitfile junit.xml -- -tags $(NO_EMBEDDED_FFI_TAG) -timeout $(TEST_TIMEOUT) -coverprofile=coverage.out $(PKGS)
	go tool cover -func=coverage.out | tail -1

# Lint the whole module, including the integration, msb, and
# microsandbox_ffi_path build-tagged files that golangci-lint's default build
# constraints otherwise omit.
lint:
	$(GOFLAGS_TRIMPATH) golangci-lint run --build-tags 'integration msb microsandbox_ffi_path' ./...

# Lint only the packages a diff touches, for the diff-gated fast loop
# (check-local-changes/check-branch-changes). `make check` and CI keep the
# full-module `lint`.
lint-changed:
	@packages="$$(./scripts/devtool.sh changed-packages $(base_option) --tags 'integration msb microsandbox_ffi_path' $(MODE))" || exit $$?; \
	if [ -z "$$packages" ]; then echo "lint-changed: no changed Go packages"; exit 0; fi; \
	echo "lint-changed:" $$packages; \
	$(GOFLAGS_TRIMPATH) golangci-lint run --build-tags 'integration msb microsandbox_ffi_path' $$packages

fmt:
	golangci-lint fmt ./...

# Format only the Go packages a diff touches, for the diff-gated fast loop.
# `make check` and CI keep the full-module `validate-fmt`.
fmt-changed:
	@packages="$$(./scripts/devtool.sh changed-packages $(base_option) $(MODE))" || exit $$?; \
	if [ -z "$$packages" ]; then echo "fmt-changed: no changed Go packages"; exit 0; fi; \
	echo "fmt-changed:" $$packages; \
	golangci-lint fmt $$packages

validate-fmt:
	$(GOFLAGS_TRIMPATH) golangci-lint fmt -d ./...

validate-fmt-changed:
	@packages="$$(./scripts/devtool.sh changed-packages $(base_option) $(MODE))" || exit $$?; \
	if [ -z "$$packages" ]; then echo "validate-fmt-changed: no changed Go packages"; exit 0; fi; \
	echo "validate-fmt-changed:" $$packages; \
	$(GOFLAGS_TRIMPATH) golangci-lint fmt -d $$packages

# Lint the GitHub Actions workflows. Pinned and run through `go run` like
# vulncheck, so CI and the dev VM share one version and no binary is installed.
# actionlint covers general workflow errors (expression types, undefined
# contexts, shellcheck on `run:`); the two condition invariants it does not cover
# are enforced by ci-guards-check. See specs/ci/ci-pipeline.md.
actionlint:
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION) $(wildcard .github/workflows/*.yml)

# Lint every tracked shell script with the shellcheck installed in the dev image
# and on the CI runner. Deliberately unpinned: the two environments are rebuilt
# independently, so their builds can differ and a finding from either must be
# fixed. The file list is carried NUL-separated, so a path containing whitespace
# survives.
shellcheck:
	@count="$$(git ls-files '*.sh' | wc -l | tr -d '[:space:]')"; \
	test "$$count" -gt 0 || { echo "shellcheck: no tracked *.sh files found" >&2; exit 1; }; \
	if [ "$${VERBOSE:-0}" = 1 ]; then shellcheck --version | grep '^version:'; fi; \
	status=0; \
	output="$$(git ls-files -z '*.sh' | xargs -0 shellcheck -- 2>&1)" || status=$$?; \
	if [ "$$status" -ne 0 ]; then \
		shellcheck --version | grep '^version:'; \
		if [ -n "$$output" ]; then printf '%s\n' "$$output"; fi; \
		exit "$$status"; \
	fi

# Refuse GNU-only commands and flags, GNU checksums, and bash-4 features in the
# tracked shell scripts, and list every finding with the rule that named it.
# shellcheck cannot see an external command's portability, and CI (ubuntu only)
# never runs the macOS path. See specs/ci/quality-gates.md.
shell-portability:
	ci/check-shell-portability.sh

run:
	go run ./cmd/agents-sandbox

# Local repository maintenance: remove merged worktrees and branches, then report the rest.
# Forward flags with ARGS, e.g. `make cleanup-branches ARGS=--dry-run`.
cleanup-branches:
	./scripts/devtool.sh cleanup-merged-branches $(ARGS)

# Test the branch/worktree cleanup command itself (fixtures only: never touches this repo).
cleanup-branches-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run CleanupMergedBranches

# Test the release-surface sweep isolation helper itself (fixtures only: no VM, no real state).
surface-sweep-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run SurfaceSweep

# Test the journeys report renderer itself (fixtures only: no VM, no real stream).
journeys-summary-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run JourneysSummary

# Run the default suite in a hermetic envelope: a module copy outside any git
# checkout and a scrubbed environment, with the host-figure sentinel pass (which
# macOS relies on, since it has no network namespace). See
# specs/testing/test-isolation.md.
test-scrubbed:
	./scripts/hermetic-envelope.sh -- make test
	./scripts/hermetic-envelope.sh --sentinel -- make test

# Strict envelope: adds a network namespace with only loopback (Linux).
# Runs the suite as uid 0, so a test must not depend on the effective uid.
# See specs/testing/test-isolation.md.
test-hermetic:
	./scripts/hermetic-envelope.sh --netns -- make test
	./scripts/hermetic-envelope.sh --netns --sentinel -- make test

# The sentinel pass alone: the strict envelope with the host figures pinned to
# non-host sentinels, so a test that still reads the real host figures fails.
# See specs/testing/test-isolation.md.
test-hermetic-sentinel:
	./scripts/hermetic-envelope.sh --netns --sentinel -- make test

# Test the hermetic envelope driver itself (fixtures only: never touches this repo).
envelope-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run Envelope

# Test the upstream-drift reporter itself (fixtures only: never touches this repo).
upstream-drift-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run UpstreamDrift

# Test the rebase-status reporter itself (fixtures only: never touches this repo).
rebase-status-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run RebaseStatus

# Test the merge-queue enqueue helper itself (fixtures only: never touches this repo).
enqueue-pr-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run EnqueuePr

# Test the review preflight that enqueue-pr calls in-process.
pr-review-gate-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestReviewGate

# Test the PR review-state snapshot, resolve, and record commands and the CodeRabbit allowance check.
pr-review-state-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run 'TestPrReview|TestCoderabbitAllowance'

# Test the bounded wait for a review round at one head.
wait-for-review-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestWaitForReview

# Test the CodeRabbit request preflight and label/comment posting.
request-coderabbit-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestRequestCoderabbit

# Test the bounded wait for a pull request's checks, including retries, head binding, and deadline teardown.
wait-for-checks-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestWaitForChecks

# Test the Greptile summary waiter and record command.
wait-for-greptile-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestWaitForGreptile

# Structural checks on the Operator brain (.operator-shared/): frontmatter,
# relative links, catalog coverage, plan citations, Read If style, partition
# isolation. See .operator-shared/guides/operator-brain-maintenance.md.
brain-check:
	./scripts/devtool.sh brain-check

# Test the brain checker itself (fixtures only: never touches this repo).
brain-check-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run BrainCheck

# Test the outstanding-backport detector itself (fixtures only: never touches this repo).
backport-audit-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run BackportAudit

# Test the scheduled-failure reporter (fixtures only: fakes gh).
scheduled-failure-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run ScheduledFailure

# Test the backport-PR opener itself (fixtures only: never touches this repo).
open-backport-pr-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run OpenBackport

# Test the changelog-fragment helper itself (fixtures only: fakes gh, never touches this repo).
new-changelog-fragment-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run NewChangelogFragment

# Test the check runner itself (fixtures only: never runs the real targets).
check-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestCheck

# The gates' targets are independent and read-only. `check`/`verify` delegate to
# scripts/check.sh, which captures each target, prints one line per target, and
# dumps the failing targets' logs last. After a failure it stops launching
# pending targets (already-running targets finish; `KEEP_GOING=1` runs all).
# The CPU-heavy targets (CHECK_HEAVY_TARGETS) run one at a time; the rest run in
# a pool of JOBS.
#
# The `go test ./test/scripts -run X` harness targets (`*-test`) are NOT in
# CHECK_TARGETS: `test` already runs that whole package, so listing them would
# execute it twice. They stay defined as selectable targets for the fast loop
# (cmd/devtool changed-targets); CI names a subset in its `lint` job and covers
# the rest through the `test` job's package run.
#
# Each heavy target parallelizes internally (~GOMAXPROCS workers), so overlapping
# them oversubscribes the box: on 16 cores a one-leaf edit took 33s at -j16, 26s
# at -j8, and 20s at -j4. Default the light pool to a quarter of the cores
# (floored at 2). nproc on Linux, hw.ncpu on macOS, with a fixed fallback;
# JOBS=<n> overrides the pool width.
JOBS ?= $(shell n=$$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 2); q=$$((n / 4)); [ "$$q" -lt 2 ] && q=2; echo "$$q")

CHECK_HEAVY_TARGETS = lint test compile-all
CHECK_LIGHT_TARGETS = validate-fmt actionlint shellcheck shell-portability docs-linkcheck ci-guards-check changelog-check brain-check
CHECK_TARGETS = $(CHECK_HEAVY_TARGETS) $(CHECK_LIGHT_TARGETS)
VERIFY_HEAVY_TARGETS = $(CHECK_HEAVY_TARGETS) test-race vulncheck deadcode
VERIFY_TARGETS = $(CHECK_TARGETS) test-race vulncheck deadcode

# The accumulated `make check` target set, expanded by make for
# devtool changed-targets' fail-safe. Not itself a check target.
print-check-targets:
	@printf '%s\n' "$(CHECK_TARGETS)"

# Read-only local gate (does not modify files): formatter check + lint + test +
# compile-all + the docs/changelog/deadcode/envelope harness tests. Run this when
# finalizing; `make fmt` fixes formatting. CI runs the same formatter check via
# `make validate-fmt`.
check:
	@CHECK_HEAVY_TARGETS="$(CHECK_HEAVY_TARGETS)" JOBS=$(JOBS) ./scripts/check.sh $(CHECK_TARGETS)

# Read-only gate for a docs/brain-only change: the documentation and brain checks,
# without the Go-heavy targets. CI still runs the full `make check`.
check-docs:
	@./scripts/check.sh brain-check docs-linkcheck

# Read-only check for CI parity: fmt-check + lint + test + race + vulncheck (does not modify files).
verify:
	@CHECK_HEAVY_TARGETS="$(VERIFY_HEAVY_TARGETS)" JOBS=$(JOBS) ./scripts/check.sh $(VERIFY_TARGETS)

# Fast per-change inner loop. The map lives in internal/devtool/changed
# (behind cmd/devtool changed-targets), the diff itself in cmd/devtool
# (changed-files). Like check/verify these are read-only,
# and unlike check they are NOT the gate: run `make check` before finalizing.
# check-local-changes covers the uncommitted working tree; check-branch-changes
# covers everything since the merge base with origin/main (override with BASE=<ref>).
# A map-script failure is an error, never "no changed files": an empty selection
# means the script succeeded and found none. The changelog-presence check always
# runs beside the selected targets: the presence rule otherwise fires only in CI.
check-local-changes:
	@loop_tmp=""; \
	cleanup() { if [ -n "$$loop_tmp" ]; then rm -rf "$$loop_tmp"; fi; }; \
	trap cleanup 0; \
	trap 'cleanup; exit 129' HUP; \
	trap 'cleanup; exit 130' INT; \
	trap 'cleanup; exit 143' TERM; \
	if [ -z "$${DEVTOOL:-}" ]; then \
		loop_tmp="$$(mktemp -d "$${TMPDIR:-/tmp}/agents-sandbox-devtool.XXXXXX")" || exit 1; \
		env -u GOOS -u GOARCH CGO_ENABLED=1 GOFLAGS="-trimpath$${GOFLAGS:+ $$GOFLAGS}" \
			go build -tags microsandbox_ffi_path -o "$$loop_tmp/devtool" ./cmd/devtool || exit 1; \
		DEVTOOL="$$loop_tmp/devtool"; export DEVTOOL; \
	fi; \
	targets="$$(./scripts/devtool.sh changed-targets local)" || { echo "check-local-changes: devtool changed-targets failed" >&2; exit 1; }; \
	if [ -z "$$targets" ]; then \
		$(MAKE) --no-print-directory changelog-presence MODE=local || exit 1; \
		echo "check-local-changes: no changed files"; exit 0; \
	fi; \
	selected="$$(printf '%s ' $$targets)"; \
	echo "check-local-changes: $$selected"; \
	$(MAKE) --no-print-directory check-selected TARGETS="$$selected" MODE=local

check-branch-changes:
	@loop_tmp=""; \
	cleanup() { if [ -n "$$loop_tmp" ]; then rm -rf "$$loop_tmp"; fi; }; \
	trap cleanup 0; \
	trap 'cleanup; exit 129' HUP; \
	trap 'cleanup; exit 130' INT; \
	trap 'cleanup; exit 143' TERM; \
	if [ -z "$${DEVTOOL:-}" ]; then \
		loop_tmp="$$(mktemp -d "$${TMPDIR:-/tmp}/agents-sandbox-devtool.XXXXXX")" || exit 1; \
		env -u GOOS -u GOARCH CGO_ENABLED=1 GOFLAGS="-trimpath$${GOFLAGS:+ $$GOFLAGS}" \
			go build -tags microsandbox_ffi_path -o "$$loop_tmp/devtool" ./cmd/devtool || exit 1; \
		DEVTOOL="$$loop_tmp/devtool"; export DEVTOOL; \
	fi; \
	targets="$$(./scripts/devtool.sh changed-targets branch $(base_option))" || { echo "check-branch-changes: devtool changed-targets failed" >&2; exit 1; }; \
	if [ -z "$$targets" ]; then \
		$(MAKE) --no-print-directory changelog-presence MODE=branch $(base_assignment) || exit 1; \
		echo "check-branch-changes: no changed files"; exit 0; \
	fi; \
	selected="$$(printf '%s ' $$targets)"; \
	echo "check-branch-changes: $$selected"; \
	status=0; \
	$(MAKE) --no-print-directory check-selected TARGETS="$$selected" MODE=branch $(base_assignment) || status=$$?; \
	if [ "$$status" -eq 0 ]; then \
		printf 'note: run make coverage-patch'; \
		if [ -n $(call shell_quote,$(value BASE)) ]; then printf ' %s' $(call shell_quote,$(base_assignment)); fi; \
		printf ' before pushing\n'; \
	fi; \
	exit $$status

# Internal: run a diff-gated selection through the check runner. The heavy set is
# filtered to the selection, since the runner rejects a heavy target it was not
# handed. MODE/BASE feed changelog-presence; CHECK_RUNNER is a test seam.
CHECK_RUNNER ?= ./scripts/check.sh
check-selected:
	@MODE="$(MODE)" $(base_assignment) CHECK_HEAVY_TARGETS="$(filter $(TARGETS),$(CHECK_HEAVY_TARGETS))$(if $(filter lint-changed,$(TARGETS)), lint-changed)$(if $(filter test-changed,$(TARGETS)), test-changed)$(if $(filter compile-changed,$(TARGETS)), compile-changed)" JOBS=$(JOBS) $(CHECK_RUNNER) $(TARGETS) changelog-presence

# Changelog presence in the fast loop: a code change with no changelog.d/
# fragment should fail locally, not only in CI. The changed list comes from
# cmd/devtool changed-files (the same diff the target map uses), with statuses so
# only an added fragment counts; the slug is checked against PR when set, or the current branch's PR
# when gh resolves one. An unresolvable base (branch mode) is skipped, not
# failed, since an undecidable diff must not block the inner loop. See
# specs/ci/changelog-fragments.md.
MODE ?= local
PR ?= $(shell gh pr view --json number --jq .number 2>/dev/null)
changelog-presence:
	@pr="$(if $(filter branch,$(MODE)),$(PR))"; \
	changed_file="$$(mktemp)"; trap 'rm -f "$$changed_file"' EXIT; \
	status=0; \
	mode="$(MODE)"; \
	if [ "$$mode" = branch ]; then \
		./scripts/devtool.sh changed-files --status $(base_option) branch >"$$changed_file" 2>/dev/null || status=$$?; \
	else \
		./scripts/devtool.sh changed-files --status local >"$$changed_file" || status=$$?; \
	fi; \
	if [ "$$status" -eq 3 ]; then \
		echo "changelog-presence: base ref unresolvable; skipping presence check"; exit 0; \
	fi; \
	if [ "$$status" -ne 0 ]; then \
		echo "changelog-presence: devtool changed-files failed" >&2; exit 1; \
	fi; \
	set -- --changed-status "$$changed_file"; \
	if [ -n "$$pr" ]; then set -- "$$@" --pr "$$pr"; fi; \
	./scripts/devtool.sh check-changelog "$$@"

# Devtool-related test/scripts harnesses in one go test invocation: the
# parallel top-level tests still run concurrently in that process.
devtool-harness-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run 'BackportAudit|ChangedFiles|ChangedPackages|ChangedTargets|CheckDocs|DocsExamples|FetchBase|OpenBackport|EnqueuePr|TestReviewGate|TestPrReview|TestCoderabbitAllowance|TestRequestCoderabbit|TestWaitForChecks|TestWaitForGreptile|TestWaitForReview'

# Test the changed-file enumerator itself (fixtures only: never touches this repo).
changed-files-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run ChangedFiles

# Test the changed-package script itself (fixtures only: never touches this repo).
changed-packages-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run ChangedPackages

# Test the changed-file map script itself (fixtures only: never touches this repo).
changed-targets-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run ChangedTargets

# Test the devtool launcher script itself (fixtures only: never runs a real devtool command).
devtool-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestDevtool

# Test the shared run-lock wrapper and the targets that use it (fixtures only).
with-run-lock-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestRunLock

all: fmt lint shellcheck shell-portability test docs-linkcheck docs-linkcheck-test changelog-check changelog-check-test build cleanup-branches-test changed-files-test upstream-drift-test rebase-status-test enqueue-pr-test pr-review-gate-test pr-review-state-test request-coderabbit-test wait-for-review-test wait-for-greptile-test wait-for-checks-test backport-audit-test open-backport-pr-test scheduled-failure-test new-changelog-fragment-test coverage-patch-test check-base-merge-test fetch-base-test

clean:
	rm -f agents-sandbox
	rm -f agents-sandbox-linux-* agents-sandbox-darwin-*
	rm -f coverage.out junit.xml

install-bash-completion:
	mkdir -p ~/.local/share/bash-completion/completions
	go run ./cmd/agents-sandbox completion bash > ~/.local/share/bash-completion/completions/agents-sandbox

# Render PlantUML diagrams in docs/diagrams/ to SVG (local preview; CI re-renders on release).
# Excludes the vendored C4-PlantUML library files (C4*.puml), which are not standalone diagrams.
docs-diagrams:
	cd docs/diagrams && for f in *.puml; do case "$$f" in C4*) ;; *) $(PLANTUML) -DRELATIVE_INCLUDE -tsvg -o . "$$f" || exit 1;; esac; done

# Validate documentation links, linking style, and YAML examples (run by `make check` and CI).
docs-linkcheck:
	./scripts/devtool.sh docs-linkcheck

# Validate the CI path classification, workflow conditions, fast-path gates,
# timeouts, release invariants, and hosted msb workflow shape. See
# specs/ci/quality-gates.md.
ci-guards-check:
	./scripts/devtool.sh ci-guards

# Test the guards checker itself (fixtures plus a self-check of this repo).
ci-guards-check-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./internal/devtool/ciguards/...
	CGO_ENABLED=1 go test -tags 'integration $(NO_EMBEDDED_FFI_TAG)' -count=1 ./internal/devtool/ciguards/...
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run CIGuards

# Test the shell-portability checker itself (fixtures only: never touches this repo).
shell-portability-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run CheckShellPortability

# Test the documentation link and YAML-example checkers.
docs-linkcheck-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run 'CheckDocs|DocsExamples'

# Validate the changelog fragment convention (shape). See specs/ci/ci-pipeline.md.
changelog-check:
	./scripts/devtool.sh check-changelog

# Test the changelog fragment checker itself, including the devtool-consuming
# presence harness.
changelog-check-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run Changelog

# Test only the pure changelog checker package (no devtool build). The CI
# changelog job runs this; the test job covers the presence harness.
changelog-checker-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./internal/devtool/changelog

# Test the CI base-SHA resolver command and its harness (fixtures only: never touches this repo).
event-base-test:
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./internal/devtool/eventbase
	$(GOFLAGS_TRIMPATH) CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run EventBase

# Test devtool classify-changes itself (fixtures only: never touches this repo).
classify-changes-test:
	CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run ClassifyChanges

# Serve the docs locally the same way GitHub Pages does (Jekyll build + live reload) at http://localhost:4000/.
docs-serve: docs-diagrams
	cd docs && bundle config set --local path vendor/bundle && bundle install && bundle exec jekyll serve --livereload

install-head: build
	mkdir -p ~/.local/bin
	cp agents-sandbox ~/.local/bin/agents-sandbox.tmp
	mv -f ~/.local/bin/agents-sandbox.tmp ~/.local/bin/agents-sandbox

install-head-and-bash-completion: install-head install-bash-completion

upgrade-deps:
	go get -u ./...
	go mod tidy
