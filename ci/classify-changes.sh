#!/usr/bin/env bash
#
# classify-changes.sh - classify a changed-file list into the `code` and `exec`
# outputs of ci.yml's `changes` gate.
#
# Usage: ci/classify-changes.sh <changed-files-list>
#
# Reads newline-separated paths from the file named by $1 and prints exactly
# three lines to stdout:
#
#   code=<true|false>
#   exec=<true|false>
#   harness=<true|false>
#
# `code` is false iff every path matches the inert set - the complement of
# mutation.yml/codeql.yml's `paths-ignore` and check-changelog.sh's presence rule
# (keep the four copies in sync; enforced by ci/check-ci-guards.sh). `exec` is
# `code` with `docs/**` removed: a docs path is inert for the runner-image build
# but not for the Go jobs (a default-suite test reads
# docs/configuration/networking.md), so a docs-only list is `code=false`,
# `exec=true`.
#
# `harness` is true when a path can affect a real harness start (the agent
# profile, the launcher's run path, the runner image, the SDK adapter, or the
# suite itself). It gates the KVM-only `msb` smoke suite: the required check runs
# only on those changes, so a docs/CI/state-only PR does not pay for twelve VMs.
# The caller defaults it to true when the base is undecidable, so an unknown
# diff runs the suite rather than skipping it.
#
# The list is read with grep directly, never via a producer into grep's quiet
# mode: grep exits at its first match, the producer then dies of SIGPIPE once the
# list outgrows the pipe buffer, and under `set -o pipefail` that 141 status reads
# as a non-match - failing open and skipping every required job. A list this
# large is ordinary, so the file indirection is load-bearing, not a style choice.
#
# An unreadable or missing file prints a diagnostic to stderr and exits non-zero:
# a caller that cannot read the list must not classify it as inert.

set -euo pipefail

if [[ $# -ne 1 ]]; then
  printf 'classify-changes: usage: %s <changed-files-list>\n' "$0" >&2
  exit 2
fi

changed_files="$1"
if [[ ! -r "$changed_files" ]]; then
  printf 'classify-changes: cannot read changed-files list: %s\n' "$changed_files" >&2
  exit 1
fi

# The `code` set is the complement of mutation.yml/codeql.yml's paths-ignore and
# check-changelog.sh's presence rule; keep the four copies in sync
# (ci/check-ci-guards.sh).
code=false
if grep -vqE '^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.idea/|internal/testutil/)|\.md$|^\.gitignore$|^\.coderabbit\.yaml$' "$changed_files"; then
  code=true
fi

# `exec` is `code` with docs/** removed: a docs/ path is inert for the image build
# but not for the Go jobs (a default-suite test reads
# docs/configuration/networking.md).
exec=false
if [ "$code" = true ] || grep -qE '^docs/' "$changed_files"; then
  exec=true
fi

# `harness` names the paths that can break a real harness start or the suite's
# own wiring: the launcher's run path (cmd/agents-sandbox/, the profiles,
# runoptions, termio, and the internal/sandbox packages `run` touches — prepare/
# creates and configures the VM, session/ drives it), the SDK adapter (msb/),
# the image build (image/, whose alternatives need their trailing separator so
# the package's `*.go` files and the embedded image/data/ scripts the launcher
# copies into the VM are both covered), and the suite's own packages (test/msb/,
# the msb workflows, and the `*_test.go` files beside a listed package).
#
# The process inputs are part of the set: the Makefile targets drive both
# suites through scripts/with-run-lock.sh, and the suites link and call packages
# outside the launcher's run path — configpaths and the sandbox runtime for the
# SDK's own home, git and naming for the suite's project identity, sysinfo for
# its memory and CPU budget, options for the idle-timeout window, hostlock for
# the reuse lock, docker for the runner-image cache refresh, and pressure
# through the doctor for the disk probe.
#
# `internal/sandbox` stays narrowed: state/, volume/, and pruning are reachable
# from the suite but covered by the default suite, so they do not justify a KVM
# run.
harness=false
if grep -qE '^(cmd/agents-sandbox/|internal/agent/|internal/runoptions/|internal/termio/|internal/configpaths/|internal/git/|internal/hostlock/|internal/sysinfo/|internal/sandbox/(analyser/|channel/|detached/|docker/|image/|learn/|learnapply/|msb/|naming/|options/|prepare/|pressure/|readback/|reprovision/|runtime/|session/|transfer/|vm/)|test/msb/|scripts/with-run-lock\.sh$|Makefile$|\.github/workflows/msb)|^go\.(mod|sum)$' "$changed_files"; then
  harness=true
fi

printf 'code=%s\n' "$code"
printf 'exec=%s\n' "$exec"
printf 'harness=%s\n' "$harness"
